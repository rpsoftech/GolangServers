# tunnel-client

`servers/tunnel-client`: a chisel reverse-tunnel client. It reads `configs.json` next to the executable (or the working directory with `--dev`) and opens `R:<remotePort>:<localPort>` tunnels to the chisel server. Logs go to `debug.log` in the same directory.

## Behaviour

- Config errors (missing file, bad JSON, failed validation) end the process with exit code 1 and a line in `debug.log`.
- A new chisel client is built for every round. When one stops or fails, it waits 3 s and builds the next. Reconnect is a loop, not recursion.
- Interrupt (Ctrl-C, SIGTERM) cancels the context and the process exits. It does not restart.
- Panics are recovered and written to `debug.log`, because the client normally runs without a console.

## Lessons

- The first version ignored `json.Unmarshal`, `NewClient` and `Client.Start` errors, called itself on every reconnect (stack grew), and restarted after Ctrl-C.
- `configs.json` holds the real server address and the chisel connection has no auth set. Add `Auth` and a server fingerprint before exposing more ports.
- `debug.log` is not rotated.
