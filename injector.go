package main

import (
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"
)

const (
	fileCheckInterval = 1 * time.Second
	// How long a new window may take to become the Slack client, and how often to check.
	pageReadyTimeout = 60 * time.Second
	pageReadyPoll    = 250 * time.Millisecond
)

type targetInfo struct {
	TargetID string `json:"targetId"`
	Type     string `json:"type"`
	URL      string `json:"url"`
}

type attachedToTargetEvent struct {
	SessionID          string     `json:"sessionId"`
	TargetInfo         targetInfo `json:"targetInfo"`
	WaitingForDebugger bool       `json:"waitingForDebugger"`
}

type detachedFromTargetEvent struct {
	SessionID string `json:"sessionId"`
}

// Injector keeps script.js and style.css injected into every Slack window: windows that
// exist when it connects, windows opened later and every reload of any of them.
type Injector struct {
	client *cdpClient
	files  *injectionFiles

	mu sync.Mutex
	// sessions maps the CDP session of each attached page to its registered script ids.
	sessions map[string][]string
}

func NewInjector(client *cdpClient, files *injectionFiles) *Injector {
	return &Injector{
		client:   client,
		files:    files,
		sessions: make(map[string][]string),
	}
}

// Run attaches to all pages and serves them until the connection to Slack closes.
func (in *Injector) Run() error {
	go in.watchFiles()

	// Every new page is paused until we have registered the injection for it, so even
	// the first document of a new window gets it. Existing pages are attached as well.
	params := map[string]interface{}{
		"autoAttach":             true,
		"waitForDebuggerOnStart": true,
		"flatten":                true,
		"filter":                 []map[string]interface{}{{"type": "page", "exclude": false}},
	}
	if err := in.client.Call("", "Target.setAutoAttach", params, nil); err != nil {
		// Older Chromium has no target filter; non-page targets are then released in onAttached.
		delete(params, "filter")
		if err := in.client.Call("", "Target.setAutoAttach", params, nil); err != nil {
			return err
		}
	}

	for msg := range in.client.Events() {
		switch msg.Method {
		case "Target.attachedToTarget":
			var ev attachedToTargetEvent
			if err := json.Unmarshal(msg.Params, &ev); err != nil {
				log.Println("bad attachedToTarget event:", err)
				continue
			}
			go in.onAttached(ev)
		case "Target.detachedFromTarget":
			var ev detachedFromTargetEvent
			if err := json.Unmarshal(msg.Params, &ev); err == nil {
				in.mu.Lock()
				delete(in.sessions, ev.SessionID)
				in.mu.Unlock()
			}
		}
	}
	return nil
}

func (in *Injector) onAttached(ev attachedToTargetEvent) {
	sid := ev.SessionID
	paused := ev.WaitingForDebugger
	resume := func() {
		if !paused {
			return
		}
		paused = false
		if err := in.client.Call(sid, "Runtime.runIfWaitingForDebugger", nil, nil); err != nil {
			log.Println("resume target:", err)
		}
	}
	// Never leave a window paused, whatever happens below.
	defer resume()

	if ev.TargetInfo.Type != "page" {
		resume()
		in.detach(sid)
		return
	}

	ids, err := in.register(sid, in.files.current())
	if err != nil {
		log.Printf("register injection in %s: %v", ev.TargetInfo.URL, err)
	}
	in.mu.Lock()
	in.sessions[sid] = ids
	in.mu.Unlock()
	resume()

	// Some documents never go through a new-document load: pages that were already open
	// when slack-mod attached, and Slack's extra windows, which it opens empty (no URL yet,
	// then about:blank) and fills from the main window. Inject into those once they become
	// the Slack client.
	if mayBecomeSlackClient(ev.TargetInfo.URL) {
		in.injectWhenReady(sid)
	}
}

func mayBecomeSlackClient(url string) bool {
	return url == "" || url == "about:blank" || strings.HasPrefix(url, "https://")
}

// injectWhenReady polls the page until it is a loaded Slack client and injects into it,
// unless the injection already ran there.
func (in *Injector) injectWhenReady(sid string) {
	check := `(` + pageCondition + `) ? (window.__slackModScript ? 'done' : ` +
		`(document.readyState !== 'loading' && document.body ? 'ready' : 'wait')) : 'wait'`

	for deadline := time.Now().Add(pageReadyTimeout); time.Now().Before(deadline); time.Sleep(pageReadyPoll) {
		if !in.hasSession(sid) {
			return
		}
		var res struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		params := map[string]interface{}{"expression": check, "returnByValue": true}
		if err := in.client.Call(sid, "Runtime.evaluate", params, &res); err != nil {
			continue
		}
		switch res.Result.Value {
		case "done":
			return
		case "ready":
			in.evaluate(sid, in.files.current())
			return
		}
	}
}

func (in *Injector) hasSession(sid string) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	_, ok := in.sessions[sid]
	return ok
}

// register makes the page run the sources in every new document (navigation, reload).
func (in *Injector) register(sid string, sources injectionSources) ([]string, error) {
	// Scripts registered while the Page domain is disabled are not run on new documents.
	if err := in.client.Call(sid, "Page.enable", nil, nil); err != nil {
		return nil, err
	}

	var ids []string
	for _, source := range sources.all() {
		var result struct {
			Identifier string `json:"identifier"`
		}
		params := map[string]interface{}{"source": source}
		if err := in.client.Call(sid, "Page.addScriptToEvaluateOnNewDocument", params, &result); err != nil {
			return ids, err
		}
		ids = append(ids, result.Identifier)
	}
	return ids, nil
}

func (in *Injector) evaluate(sid string, sources injectionSources) {
	for _, source := range sources.all() {
		params := map[string]interface{}{"expression": source}
		if err := in.client.Call(sid, "Runtime.evaluate", params, nil); err != nil {
			log.Println("evaluate injection:", err)
		}
	}
}

func (in *Injector) detach(sid string) {
	if err := in.client.Call("", "Target.detachFromTarget", map[string]interface{}{"sessionId": sid}, nil); err != nil {
		log.Println("detach target:", err)
	}
}

// watchFiles swaps the registered sources when script.js or style.css change, so a reload
// of a Slack window (Ctrl+R) picks up a new build without restarting Slack.
func (in *Injector) watchFiles() {
	ticker := time.NewTicker(fileCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-in.client.Done():
			return
		case <-ticker.C:
		}

		changed, err := in.files.reload()
		if err != nil {
			log.Println("reload injection files:", err)
			continue
		}
		if !changed {
			continue
		}

		sources := in.files.current()
		in.mu.Lock()
		sessions := make(map[string][]string, len(in.sessions))
		for sid, ids := range in.sessions {
			sessions[sid] = ids
		}
		in.mu.Unlock()

		for sid, oldIDs := range sessions {
			for _, id := range oldIDs {
				params := map[string]interface{}{"identifier": id}
				if err := in.client.Call(sid, "Page.removeScriptToEvaluateOnNewDocument", params, nil); err != nil {
					log.Println("remove old injection:", err)
				}
			}
			ids, err := in.register(sid, sources)
			if err != nil {
				log.Println("register new injection:", err)
			}
			in.mu.Lock()
			if _, ok := in.sessions[sid]; ok {
				in.sessions[sid] = ids
			}
			in.mu.Unlock()
		}
		log.Println("injection files changed, reload Slack windows (Ctrl+R) to apply")
	}
}
