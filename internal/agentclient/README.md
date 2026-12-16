# Agent client

This package is a client for the Dill agent protocol, used by Brine over a pinned HTTPS connection (`NewHTTPS`, `Pairing.Open` and the deployment clients). It is not the agent, an interactive user session, an authorization service or an audit system.

`Binding`, `VerifyProof`, `Session` and `SessionBytes` authenticate the agent: the caller supplies an out-of-band enrolled agent key and engine binding, and `Session` verifies a signed proof over a fresh nonce. A client owns one HTTP/1 connection. `Session` proves identity on that connection and every later request uses it; no redial is permitted. Connection loss, cancellation of the lifetime context or a non-200 response permanently invalidates the client and its epoch. Open a new client and verify a new proof to reconnect. Calls serialize on one connection, so a log stream prevents other calls until it ends. Call `Close` on teardown.

Inspection commands, paths and log events may contain secrets. Do not log, persist, cache or automatically resume them. `Logs` invokes its sink synchronously, with a context canceled at teardown and a five-second deadline per event. The sink must cooperate with that context and return promptly; an uncooperative sink can block teardown. After a valid end frame the client allows five seconds for EOF and rejects trailing frames. A non-200 response retires the client immediately, while its bounded error body can still be read.

The SSH/Unix-socket client and the environment reveal call were removed. Reveal returns only if Dill adds it over HTTPS.
