package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
)

// pageCondition limits injection to the top frame of the Slack client:
// injected scripts run in every frame and every window, including Slack's helper pages.
const pageCondition = `window.top === window && ` +
	`(location.hostname === 'app.slack.com' || location.hostname === 'app.slack-gov.com')`

// injectionSources is what gets evaluated in a page: one expression for the styles and one
// for the script, each running at most once per document.
type injectionSources struct {
	style  string
	script string
}

func (s injectionSources) all() []string {
	return []string{s.style, s.script}
}

func buildSources(script, style []byte) (injectionSources, error) {
	css, err := json.Marshal(string(style))
	if err != nil {
		return injectionSources{}, err
	}

	// The <style> goes to the end of <body> so it wins over Slack's own styles; injected
	// scripts run before the document is parsed, so wait for the body when needed.
	styleSource := fmt.Sprintf(`if (%s && !window.__slackModStyle) {
  window.__slackModStyle = true;
  (function () {
    var css = %s;
    var add = function () {
      var el = document.createElement('style');
      el.id = 'slack-mod-style';
      el.textContent = css;
      (document.body || document.documentElement).appendChild(el);
    };
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', add, { once: true });
    } else {
      add();
    }
  })();
}
`, pageCondition, css)

	// A block, not a function, keeps the script's top-level var and function
	// declarations global, as with a plain <script>. The newline before the closing
	// brace keeps a trailing line comment (e.g. a sourceMappingURL) harmless.
	scriptSource := fmt.Sprintf("if (%s && !window.__slackModScript) {\nwindow.__slackModScript = true;\n%s\n}\n",
		pageCondition, script)

	return injectionSources{style: styleSource, script: scriptSource}, nil
}

// injectionFiles holds injection/script.js and injection/style.css and notices when they change.
type injectionFiles struct {
	scriptPath string
	stylePath  string

	mu      sync.Mutex
	stamp   string
	sources injectionSources
}

func loadInjectionFiles() (*injectionFiles, error) {
	scriptPath, err := findInjectionAsset("script.js")
	if err != nil {
		return nil, err
	}
	stylePath, err := findInjectionAsset("style.css")
	if err != nil {
		return nil, err
	}

	files := &injectionFiles{scriptPath: scriptPath, stylePath: stylePath}
	if _, err := files.reload(); err != nil {
		return nil, err
	}
	return files, nil
}

func (f *injectionFiles) current() injectionSources {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sources
}

// reload re-reads both files if their size or modification time changed and reports
// whether the sources were updated.
func (f *injectionFiles) reload() (bool, error) {
	stamp, err := fileStamp(f.scriptPath, f.stylePath)
	if err != nil {
		return false, err
	}

	f.mu.Lock()
	unchanged := stamp == f.stamp
	f.mu.Unlock()
	if unchanged {
		return false, nil
	}

	script, err := os.ReadFile(f.scriptPath)
	if err != nil {
		return false, err
	}
	style, err := os.ReadFile(f.stylePath)
	if err != nil {
		return false, err
	}
	sources, err := buildSources(script, style)
	if err != nil {
		return false, err
	}

	f.mu.Lock()
	f.stamp = stamp
	f.sources = sources
	f.mu.Unlock()
	return true, nil
}

func fileStamp(paths ...string) (string, error) {
	stamp := ""
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		stamp += fmt.Sprintf("%s:%d:%d;", path, info.Size(), info.ModTime().UnixNano())
	}
	return stamp, nil
}
