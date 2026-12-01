# peer: working notes for agents

Part of the working contract in the root `AGENTS.md`, which says what pneu is and the rules that hold everywhere. This file covers the peer listener and `peers.json`.

- The peer listener (`internal/peer`, docs/client.md "The link"; only with
  `"peer": {"port": N}` in the config, and only with the control socket up)
  binds this node's own tailnet addresses from tailscaled's LocalAPI
  (`internal/tailscale`: the fixed root-owned socket, never a path from the
  environment, 2s per call), reconciled every 10s, never a wildcard. TLS
  1.3, HTTP/2 only, `RequireAnyClientCert`, no session tickets; the pin (SPKI
  SHA-256 in the live generation of `peers.json`) and the whois predicate are
  checked in `VerifyConnection`, and a connection is registered only after
  its full handshake (Go checks the client's CertificateVerify after
  VerifyConnection), under the lock a reload takes. Each connection holds a
  60s whois lease, renewed by a 10s sweep whatever it carries, and is closed
  with all its streams when the lease lapses or whois refuses. Every request
  goes through `web.PeerHandler`: the peer is looked up afresh
  (`Identify`), Host must be a listener address, there's no cookie, Origin
  or nonce, `Page.Origin` is the peer record's (`Server.origin`, never a
  header), and every answer carries `Pneu-Protocol`. Routes come from the
  table: `Local` ones aren't served there unless `Upstream` (`/events`);
  `PeerOnly` (`/peer/hello`) exists only there. Logs name peers and nodes,
  never certificates or pins.
- `peers.json` (`$XDG_STATE_HOME/pneu`, 0600, O_NOFOLLOW, a generation and
  a hash over its content) is written only by `pneu peer add|remove` under
  an flock on `peers.lock`, a file never replaced (N8), with temp + fsync +
  rename + fsync dir. They hold the lock until the daemon acknowledges
  (`control.ReloadPeers`, 5s) naming generation and hash; a removal is
  acknowledged only once that peer's connections are closed and their
  handlers returned, including connections that closed before it (a
  connection leaves the registry only when finished). No daemon: "applies at next start". No ack: "pending",
  never "done". The server's key pair is `peer/server.pem` (dir exactly
  0700, file 0600, both checked on every load).
