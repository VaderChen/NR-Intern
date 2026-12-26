# Never Rest Intern

[繁體中文](README.md) · [English](README.en.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

NR-Intern is a desktop AI agent written in Go. It keeps working from the current conversation, verified tool results, and persisted state. Simple requests are handled directly, while longer tasks can be planned, executed step by step, and verified.

![NR-Intern conversation interface](images/cap0001.jpg)

## Highlights

- Extensible provider routing for OpenAI-compatible Chat Completions, custom Responses endpoints, OpenAI Codex Responses authenticated through ChatGPT/Codex OAuth, and native Claude Platform Messages API. When a Codex account has usage-limit reset credits, they can be redeemed from the provider settings; the confirmation shows how many remain and when the next one expires.
- A `Workspace → Project → Session` hierarchy with per-conversation provider and model selection.
- Standing instructions on workspaces and projects: write the working rules once and every conversation and schedule carries them. `AGENTS.md` / `CLAUDE.md` in a project directory is also provided to the model automatically. Skills (`SKILL.md`) in `.agents/skills` and `.claude/skills` are listed by description and read in full only when needed. One setting turns both off.
- Multiple ordered work plans with drag-and-drop ordering, step states, and tool-backed evidence.
- Configurable Thinking levels; lock plans for sequential work or unlock them to switch between unfinished plans. Different sessions can work concurrently.
- A standalone schedule section: each schedule carries its own recurrence and sandbox, and starts a new conversation on time.
- Durable runs, replayable SSE, streamed responses, and reconnection support. After a UI restart, choose which conversations to reconnect; interrupted work retains a retry option.
- Open files produced by tools directly from the conversation. If the model still returns no summary after a retry, the run reports the files once completion checks pass. The files also appear when you reopen the conversation.
- Recovery controls, an optional persistent notification center, pause/resume/cancel-all for runs, and redacted diagnostic exports.
- Global search, safe backup/restore, and a read-only permissions center with pre-restore snapshots.
- Download a configuration bundle with credential fields redacted to reference provider, MCP, reverse-proxy, and service settings on another machine.
- Version information and update checks in the About page.
- You can keep typing while a conversation is running; later messages are stored in the browser's IndexedDB Durable Outbox and submitted in order after the active run ends. Network retries reuse the same Idempotency-Key.
- Automatic context compaction with a history character limit, persistent memory, and configurable memory scopes.
- Optional experimental Memory Space reuses preferences, decisions, and procedures with near-duplicate handling, project-first scopes, compact recall, and failure-triggered memory lookup.
- Per-run input, output, and total token usage, with session totals stored independently of run-history retention. Main, summary, and fallback model usage is recorded separately for cost estimates; unpriced models show tokens only.
- Native file, document, shell, SSH, and planning tools protected by sandboxes and execution approval.
- Memory-isolated projects keep conversations, plans, attachments, and work files on a dedicated RAM disk. Only backend-confined tools in a single isolated workspace may skip per-call approval; shell, SSH, MCP, external conversion, and rendering are not exempt. Creating new projects can be disabled under Experimental features without changing existing projects.
- The compact tool set includes document reading, creation, and conversion; extended tools, tool retrieval, and native or instruction tool-call modes are also available.
- Indexed paging for long conversations, question previews, and section navigation. Cumulative usage uses K/M notation with exact values on hover.
- Bounded, cancellable waiting with `wait_for`, plus `ssh_wait` polling for read-only remote checks so deployments are confirmed by bytes, SHA-256, or service readiness instead of an early upload return.
- `http_fetch` reads external resources: HTML becomes plain text, localhost and private addresses are allowed by default, and the whole tool can be switched off from system settings.
- A built-in MCP client connects to local stdio, legacy SSE, or remote Streamable HTTP servers and places their tools under the same permission and approval flow. The model can also read the resources a server provides. Prompts provided by a server are yours to choose: type `/` at the start of the message box, pick one, and review it before sending.
- An optional NetPass reverse proxy can expose the backend API without publishing the desktop control UI.
- Provider enablement, model discovery, tool permissions, and audit records.
- Light and dark appearance with Auto, Traditional Chinese, English, Japanese, and Korean interfaces.
- Desktop support for Windows x64, Windows ARM64, and macOS ARM64.
- On macOS, a status item is installed at startup. The UI can be hidden while work continues, then restored from the menu or by launching the app again.
- On Windows, a Tray Icon is installed at startup. Left-click restores the UI and the context menu can open NR-Intern or exit it, including when the UI uses the browser fallback.
- A device-local memo pad is available from the sidebar for notes that should not be sent to the agent.
- Before the agent changes a file with its built-in file and document tools, the original content is saved. “Restore files” below an answer returns the files to their state before that run, and the restore can be undone. Files changed by commands or MCP tools are not covered. The feature can be turned off in the tool settings.
- You can branch a conversation from any answer and continue in a different direction without affecting the original. Files in the conversation’s own folder are copied; project folders are shared between conversations and are not copied.
- When many files need to be read, the agent can hand the reading to separate subtasks and take back only the conclusions. Subtasks are read-only and up to 3 run at a time. The feature is off by default and can be turned on in the tool settings; it is not recommended for local models that handle one conversation at a time.
- With the official Claude or OpenAI API, “Fast mode” in the provider settings speeds up answer output. It usually costs at least twice the standard price, so it is off by default. When the model does not support it or its limit is reached, standard speed is used automatically.
- With the official Claude API, “Upload only new messages” in the provider settings avoids re-uploading the whole conversation at every step. Anthropic then keeps the conversation in memory for up to one hour, so it is off by default.
- With the official Claude API, “Web search” lets answers use current web content with source links. Anthropic bills each search separately, so it is off by default.
- The backend configuration file can name check programs that run before and after tools, for example to forbid certain commands or to check formatting after a file is written. If a check before a tool objects or does not finish normally, the tool is not run. A check can also run before the agent finishes, for example to send it back to work while tests are failing. See [check programs](docs/ai-agent/ARCHITECTURE.md#工具執行前後的檢查程式) (Traditional Chinese).
- Attached images are shown directly to models that support images, as are image files the agent reads and images returned by MCP tools. Images are resized first and camera metadata is removed from photos. Models without image support receive a text note instead, and the feature can be turned off in the tool settings.
- “Let the model view PDFs directly” in the tool settings shows the model attached PDFs and scanned pages as they look. It is off by default because every page adds usage; without it, the agent can still read the text of a PDF.
- Long builds, tests, and development servers can run in the background while the agent keeps working, reads their output, or waits for a ready message. They are stopped automatically when the run ends.
- Screen capture is available beside the conversation input. On macOS it opens the system region capture and an editor for rectangles, lines, and text; copying or closing the editor updates the clipboard with the edited image. Windows opens the system snipping interface.

The interface language controls only the UI and an uncustomized default name. The agent infers the user's preferred language from the current message, recent conversation, and explicit preferences.

Latest update: **1.26.1226 build 1900** cuts CPU and memory use, shortens multi-step tasks, and raises the prompt cache hit rate. It adds file restore, conversation branches, background commands, image input, project instructions and skills, check programs, and MCP resources and prompts. Figures come from synthetic tasks with a simulated provider. See the [release notes (Traditional Chinese)](docs/ai-agent/CHANGELOG.md) for validation and upgrade limits.

## Getting started

1. Create a local configuration from `configs/ai-agent/config.example.json`.
2. Configure the provider endpoint, model, and required credentials locally or through the administration interface.
3. Create a workspace, project, and session, then assign work from the conversation view.

Runtime configuration, generated data, and credentials must remain outside version control. See the documents below for the architecture, API, and security design.

Conversations, work status, and settings are stored by the backend. Notifications are off by default and can be enabled in general settings.
Configuration bundles exclude conversations and attachments and are not full backups. Review URLs, account names, and paths before sharing.

Back up before upgrading. Older runs, event files, and inactive memories beyond the retention period are automatically cleaned up; session transcripts remain. Export usage and audit data separately for long-term records. See the [retention rules](docs/ai-agent/DEVELOPMENT.md#長對話讀取與儲存維護).

## Documentation

[Open the documentation website](https://vaderchen.github.io/NR-Intern/)

- [Architecture](https://vaderchen.github.io/NR-Intern/architecture.html)
- [Document tools](https://vaderchen.github.io/NR-Intern/document-tools.html)
- [Development](https://vaderchen.github.io/NR-Intern/development.html)
- [HTTP API](https://vaderchen.github.io/NR-Intern/http-api.html)
- [Security](https://vaderchen.github.io/NR-Intern/security.html)
- [OpenAPI contract](https://vaderchen.github.io/NR-Intern/openapi.html)

## Data security

- The repository contains sample configuration only. Provider, OAuth, MCP, and NetPass keys, SSH credentials, logs, runtime data, and release artifacts are excluded by `.gitignore`.
- Documentation and examples use relative paths, localhost, or example domains; no developer-specific absolute directory is included.
- Never commit API keys, tokens, private keys, certificates, signing identities, or real service addresses.

## Licensing

This project is provided under the [NR-Intern License v1.1](LICENSE.en.md).
The license text and [commercial licensing notes](COMMERCIAL-LICENSE.md) govern use and separate licensing.

Third-party components remain subject to their respective bundled licenses.
