# Slack-Mod

Inject __JS__ and __CSS__ into the Official Slack Desktop Client. Works as a loader over the standard client.

## How it works

slack-mod starts Slack with a remote debugging port and stays running in the background
until Slack exits. It injects `injection/script.js` and `injection/style.css` (next to the
executable or in the working directory) into:

- every Slack window, including the extra windows opened with Ctrl+click;
- every reload of a window (Ctrl+R).

Each document gets the injection once, and only the top frame of the Slack client
(`app.slack.com`) gets it.

When `script.js` or `style.css` change, slack-mod picks them up within a second: reload a
Slack window (Ctrl+R) to apply them, no restart needed.

To attach to a Slack that is already running with `--remote-debugging-port=PORT` instead of
launching a new one:

```sh
slack-mod -attach PORT
```

## Build

### Windows

```sh
go build -ldflags "-s -w -H=windowsgui" -o slack-mod.exe
```

### macOS

```sh
go build -ldflags "-s -w" -o slack-mod
```

### Linux

```sh
go build -ldflags "-s -w" -o slack-mod
```

The macOS and Linux binaries run cleanly in the background when launched from the terminal, so no extra console window is created. If you prefer to start them detached from the shell session, use `nohup` or append `&` when launching.
