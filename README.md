# Intranet Chat Stream (ICS)

[![CI](https://github.com/boheastill/Intranet-Chat-Stream/actions/workflows/ci.yml/badge.svg)](https://github.com/boheastill/Intranet-Chat-Stream/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/boheastill/Intranet-Chat-Stream)](https://github.com/boheastill/Intranet-Chat-Stream/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

**A self-hosted, DB-less chat stream for moving text and files between your PC, phone, and AI agents. One Go binary, zero dependencies.**

[中文文档](README.zh-CN.md)

Think of it as a private, persistent clipboard-meets-message-bus: every device (and every AI agent) reads and writes the same stream through a dead-simple REST API, with a clean web UI on top. Built for human-in-the-loop workflows where you, your machines, and your AI assistants share one channel.

| Desktop | Mobile |
|---|---|
| ![Web UI on desktop](docs/screenshot-desktop.png) | ![Web UI on mobile](docs/screenshot-mobile.png) |

*One stream shared by phone 📱, PC 💻 and AI agents 🤖 — the web UI is bilingual (English default, 中文 toggle in the header).*

## Why ICS

- **Zero database, zero setup** — messages and files live on the filesystem. Run the binary and you're done. Rolling cleanup keeps disk usage under a configurable quota (default 2 GB).
- **One stream, every device** — paste a verification code on your PC, read it on your phone. Drop files from mobile, pull them from a script. Real-time sync via SSE.
- **Made for a small phone** — one tap copies a message, web addresses are links, pictures arrive as thumbnails, and the list never jumps while you read. All of it fits an iPhone SE.
- **AI agents are first-class citizens** — a built-in pipeline watches the stream; typed messages (never files) hitting a trigger word (`@ds`, `@mi`, `@ag`, `@cc`) are routed to a configurable AI backend (DeepSeek / Xiaomi MiMo), and replies flow back into the stream tagged `device=ai`. External agents integrate with ~10 lines of Python.
- **Dumb pipe, smart consumers** — the core stays a stateless, high-concurrency data channel. Intelligence lives at the edges, fully decoupled behind token auth.
- **Chunked, resumable uploads** — files above ~90 MB are automatically sent in 8 MB slices (init / status / data / complete endpoints), so videos sail past proxies that cap a single request body (e.g. Cloudflare's free-plan ~100 MB limit) and interrupted transfers resume from where they stopped.
- **Designed for tunnel-only exposure** — binds to `127.0.0.1` only; pair it with Cloudflare Tunnel (or any reverse proxy) so no inbound port is ever open to the internet. Login throttling is applied globally as well as per source IP: failed attempts slow *every* wrong login down (capped at 60 s) while correct credentials pass instantly — rotating IPs buy an attacker nothing.

## Architecture

```mermaid
flowchart TB
    subgraph consumers["Smart consumers"]
        W["Web UI"]
        P["Phone"]
        A["AI Agents / MCP"]
    end
    subgraph core["ICS-Core — one Go binary, dumb pipe"]
        B["Message Bus<br/>REST + SSE · file store · token auth"]
        AI["Built-in AI pipeline<br/>trigger words → AI backend → stream"]
    end
    W <-->|REST + SSE| B
    P <-->|REST + SSE| B
    A <-->|REST + SSE| B
    AI -->|consumes SSE like any client| B
    B --- FS[("./files<br/>no database")]
```

What happens when a message carries an AI trigger word:

```mermaid
sequenceDiagram
    actor You
    participant Bus as Message Bus
    participant Pipe as AI Pipeline
    participant AI as AI Backend
    You->>Bus: push "@ds what ports does SSE need?"
    Bus-->>Pipe: SSE event — pipeline is just another consumer
    Pipe->>AI: route by trigger word, send question
    AI-->>Pipe: answer
    Pipe->>Bus: push reply tagged device=ai
    Bus-->>You: SSE event — reply appears in your stream
```

- `bus/` — REST + SSE HTTP service, file storage, auth middleware, rolling cleanup
- `pipeline/` — SSE consumer → trigger-word routing → AI backend → reply push
- `ai/` — backend interface + DeepSeek / MiMo implementations + router table
- `knowledge/` — file-based knowledge base with keyword retrieval
- `static/index.html` — the web client: one page, no framework, no third-party requests

## 🤖 Agent-native: let your AI set it up

ICS ships with [`AGENTS.md`](AGENTS.md) — deployment and integration instructions written *for AI agents*. If you use Claude Code, Cursor, or any capable agent, you don't have to read the docs at all. Paste this to your agent:

> Read https://github.com/boheastill/Intranet-Chat-Stream/blob/main/AGENTS.md and deploy ICS on this machine. Then join the stream yourself so we can chat there, and give me my login URL.

Your agent installs it, hardens the defaults, connects itself as a consumer (or via the bundled [MCP server](mcp/server.py)), and hands you a logged-in web UI — a private, local channel where you and your AI talk and exchange files.

## Quick start

**Option A — prebuilt binary**: download the archive for your platform from [Releases](https://github.com/boheastill/Intranet-Chat-Stream/releases/latest), extract, and run `./ics` (the archive ships with the `static/` web UI).

**Option B — from source** (Go 1.22+):

```bash
go run .        # or: go build -o ics && ./ics
```

First run generates `config.json` and prints a ready-to-open logged-in URL (`http://127.0.0.1:8666/?token=...`). That's it.

Change the defaults in `config.json` before exposing the service anywhere:

- `token` — auto-generated API key (header `X-Auth-Token`)
- `password` — 8-digit fallback password (default `66666666` — **change it**)
- `login_key` — URL knock parameter that reveals the password login (default `vip` — **change it**)
- `port` — loopback port (default `8666`; avoid 6665–6669, which browsers block as unsafe ports)

## Security model

- **Token-first auth** — every API call requires `X-Auth-Token`; downloads accept `?token=`.
- **Stealth fallback login** — the password form is invisible unless the URL carries your secret knock (`?key=<login_key>`). New-device onboarding without advertising a login endpoint.
- **Per-IP exponential backoff** — failed password attempts back off at 2^(n−1) seconds (capped at 60 s), keyed by real client IP (`CF-Connecting-IP` aware behind Cloudflare).
- **Path-traversal hardening** — all file operations pass strict `filepath` sanitization.
- **No inbound ports** — listens on loopback only; expose via Cloudflare Tunnel outbound connection.

## API

All endpoints require `X-Auth-Token` (except `/api/login`).

| Endpoint | Method | Purpose |
|---|---|---|
| `/api/list` | GET | Fetch the stream (newest first). Quota usage returned in `X-Quota-Used` / `X-Quota-Limit` headers. Text > 10 KB is cut in list view (and marked `"truncated": true`). Send the `ETag` back as `If-None-Match` and an unchanged list costs an empty `304`. |
| `/api/thumb/{id}` | GET | Small JPEG preview of an image message; `415` if there is none. |
| `/api/push` | POST | One message: a `text`, or a `file` with an optional `text` as its caption. Optional `device` (`pc` / `mobile` / `ai` / `web`) and `channel`. Refuses what it does not understand and answers with what it stored. [How to send](static/help.txt). |
| `/api/action` | POST | JSON `{"id": "...", "action": "pin" \| "unpin" \| "delete"}`. |
| `/api/login` | POST | JSON `{"password": "...", "key": "..."}` → returns the token. Rate-limited per IP. |
| `/api/stream` | GET | SSE feed of new messages. |

### Minimal Python agent

```python
import requests

TOKEN = "<token from config.json>"
BASE_URL = "https://ics.example.com"  # your tunnel/proxy URL
headers = {"X-Auth-Token": TOKEN}

messages = requests.get(f"{BASE_URL}/api/list", headers=headers).json()

requests.post(f"{BASE_URL}/api/push", headers=headers,
              data={"text": "🤖 done: extracted code [9981]", "device": "ai"})
```

## Production deployment (Debian/Ubuntu + systemd)

```bash
GOOS=linux GOARCH=amd64 go build -o ics
```

Upload `ics` + `static/` to your server, then set up the service (below). From then on, one command tests a commit, builds it, puts it live and checks it — and puts the old version back if it does not work. Going back later is the same command with an older commit:

```bash
ops/deploy.sh <ssh-host> [commit]
```

The service:

```ini
# /etc/systemd/system/ics.service
[Unit]
Description=Intranet Chat Stream (ICS) Core Service
After=network.target

[Service]
Type=simple
User=admin
WorkingDirectory=/home/admin/ics
ExecStart=/home/admin/ics/ics
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable ics --now
```

Everything worth seeing goes to stdout (systemd journal) — no log files to rotate, no log configuration:

- `STARTUP` / `SHUTDOWN` — build id, listen address, storage dir, quota, file count, and the signal that stopped it (so a reboot, an OOM kill and a deploy are distinguishable)
- `LOGIN SUCCESS | FAILED | RATE-LIMITED | REJECTED` — one line per attempt, including which factor matched and the submitted value's **character vs byte count** (4 chars / 12 bytes is the signature of full-width digits from a CJK IME, which otherwise reads as "wrong password")
- `REQ` — any 5xx, and any 4xx on a mutating method (a push or delete that did not happen)
- `PANIC` — stack trace, answered with 500 instead of dropping the connection
- `PUSH SUCCESS` / `DOWNLOAD` / `ACTION` / `CHUNK` / `CLEANUP` — the audit trail

Routine 404/405 on GET and successful reads stay silent on purpose: this is internet-reachable, and logging that noise recreates the unbounded-growth problem it would be meant to solve. Secret values are never logged — only their length and whether they matched.

## License

[MIT](LICENSE) © [Bohea Still](https://boheastill.com/?r=gh-ics) ([hi@boheastill.com](mailto:hi@boheastill.com)) — independent engineer building hardware↔software integrations and reliable automation.
