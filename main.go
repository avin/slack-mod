package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"
)

const (
	retryInterval = 1 * time.Second // Delay between attempts to reach Slack's debugging endpoint
	maxRetries    = 30              // Attempts before giving up
)

func allocateDebuggingPort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()

	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.New("unexpected listener address type")
	}

	return addr.Port, nil
}

// getBrowserWebSocketURL returns the browser-level DevTools endpoint, which sees every window.
func getBrowserWebSocketURL(port int) (string, error) {
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/version", port))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var data struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return "", err
	}
	if data.WebSocketDebuggerURL == "" {
		return "", errors.New("no browser WebSocket URL")
	}
	return data.WebSocketDebuggerURL, nil
}

func waitForBrowserWebSocketURL(port int) (string, error) {
	var lastErr error
	for retries := 0; retries < maxRetries; retries++ {
		url, err := getBrowserWebSocketURL(port)
		if err == nil {
			return url, nil
		}
		lastErr = err
		time.Sleep(retryInterval)
	}
	return "", fmt.Errorf("failed to reach Slack's debugging endpoint: %w", lastErr)
}

func main() {
	attachPort := flag.Int("attach", 0, "attach to a Slack already started with --remote-debugging-port=`PORT` instead of launching it")
	flag.Parse()

	files, err := loadInjectionFiles()
	if err != nil {
		log.Fatalln("Error loading injection files:", err)
	}

	port := *attachPort
	if port == 0 {
		port, err = allocateDebuggingPort()
		if err != nil {
			log.Fatalln("Error allocating debugging port:", err)
		}
		if err := launchSlack(port); err != nil {
			log.Fatalln("Error launching Slack:", err)
		}
	}

	wsURL, err := waitForBrowserWebSocketURL(port)
	if err != nil {
		log.Fatalln("Error getting WebSocket URL:", err)
	}

	client, err := dialCDP(wsURL)
	if err != nil {
		log.Fatalln("Error connecting to Slack:", err)
	}
	defer client.Close()

	// Stays running while Slack is open to inject into new windows and reloads.
	if err := NewInjector(client, files).Run(); err != nil {
		log.Fatalln("Error injecting:", err)
	}
}
