# Quick start

This guide puts the public user flow first. Source checkout examples are in the
development section at the end.

SourceMux's niche is a Go single-binary CLI plus stdio MCP server that routes
agent research across configured search, fetch, docs, research, and synthesis
providers. For most users there are two narrow setup paths:

1. **Self-use CLI path:** install the binary, create one explicit config file,
   then run `search`, `fetch`, `docs-search`, or `research`.
2. **Agent skill path:** after the CLI works, run `sourcemux bootstrap ...` to
   generate a host-specific routing skill that calls the same CLI with the
   selected `--config` path.

## Public user flow

Install `sourcemux` on your `PATH` first. The current verified public baseline
(checked 2026-12-15) is `v0.4.1`: GitHub Release assets, the Homebrew cask in
`500tpig/homebrew-tap`, the Scoop manifest in `500tpig/scoop-bucket`, and the
npm package `sourcemux` are published. For future versions, verify the release,
tap, bucket, and npm registry before describing package-manager channels as
available.

Choose one published install channel:

```bash
go install github.com/500tpig/sourcemux-go/cmd/sourcemux@latest
```

GitHub Release downloads:

```text
https://github.com/500tpig/sourcemux-go/releases/tag/v0.4.1
```

Homebrew cask:

```bash
brew tap 500tpig/tap
brew install --cask sourcemux
```

Scoop:

```powershell
scoop bucket add 500tpig https://github.com/500tpig/scoop-bucket.git
scoop install 500tpig/sourcemux
```

npm:

```bash
npm install -g sourcemux
npx sourcemux version
```

Use one explicit user config file:

```text
~/.config/sourcemux/sourcemux.json
```

SourceMux does not auto-scan `~/.config/sourcemux`; every runtime command uses
that file because it is passed with `--config`.

## 1. Create user config

```bash
sourcemux --config ~/.config/sourcemux/sourcemux.json setup --non-interactive \
  --api-url "https://your-grok-compatible-endpoint.example/v1" \
  --api-key "sk-your-key" \
  --model "grok-4.20-fast" \
  --json
```

For a native xAI Responses API endpoint with both web and X search tools:

```bash
sourcemux --config ~/.config/sourcemux/sourcemux.json setup --non-interactive \
  --api-url "https://api.x.ai/v1" \
  --api-key "sk-your-xai-key" \
  --model "grok-4.20-fast" \
  --api-type responses \
  --send-search-flag \
  --response-tools web_search,x_search \
  --json
```

Never commit a real `sourcemux.json`.

## 2. Verify config

```bash
sourcemux --config ~/.config/sourcemux/sourcemux.json config path
sourcemux --config ~/.config/sourcemux/sourcemux.json config list --json
sourcemux --config ~/.config/sourcemux/sourcemux.json doctor --json
```

`config list` masks secrets and does not probe the network. `doctor` is
local-only by default; use `doctor --probe` or `probe` only when you explicitly
want live provider checks.

## 3. Run CLI commands

```bash
sourcemux --config ~/.config/sourcemux/sourcemux.json search "latest Go release notes" --profile auto --fallback-after 180s --timeout 300s --json
sourcemux --config ~/.config/sourcemux/sourcemux.json search "latest community feedback on GPT-5.4 Codex" --platform Twitter --profile auto --fallback-after 180s --timeout 300s --json
sourcemux --config ~/.config/sourcemux/sourcemux.json docs-search "next.js middleware auth" --json
sourcemux --config ~/.config/sourcemux/sourcemux.json fetch "https://example.com" --profile auto --json
sourcemux --config ~/.config/sourcemux/sourcemux.json fetch "https://example.com" --profile cheap --json
sourcemux --config ~/.config/sourcemux/sourcemux.json plan "Evaluate current Go module proxy behavior" --depth standard
sourcemux --config ~/.config/sourcemux/sourcemux.json research "Evaluate the current status of Go modules" --depth standard --profile auto --json
```

CLI and MCP searches share one deadline across Grok endpoints. If a retry
would take at least the remaining budget at the last observed latency plus
backoff, the pool moves to the next endpoint in the selected profile.
The last endpoint keeps its normal retry policy. This does not shorten an
in-flight request.

For Grok diagnostics, inspect `route_decision[].sub_attempt_details` in
`search --json` or `_meta.route_trace.route_decision[].sub_attempt_details`
in MCP `web_search` with `include_trace=true`, including failed searches.
For `grok-pool`, `sub_attempts` counts HTTP attempts across endpoints.
Each entry records the endpoint name, attempt number within that endpoint,
status, HTTP code when available, latency through response headers, remaining
deadline budget in milliseconds before backoff (if bounded), and retry reason
when a retry is scheduled. An HTTP success can still fail during body parsing.

For Grok Web `grok-chat-fast`, set `apiType` to `responses` and `sendSearchFlag` to `false`. Both CLI `search` and MCP `web_search` then request live search in the prompt without sending explicit tools. For X queries, ask for original posts and publication times. The model decides whether to search.

Use `search --profile auto --platform Twitter` for freshness/community discovery, `docs-search`
or direct `exa-search` for source-first docs/API discovery, and `fetch --profile auto` to
verify key URLs before source-critical claims. `plan` is offline and
deterministic. `research` defaults to `profile=auto`, which follows
`searchPolicy.autoPreference`; with the public `intent-based` default,
configured heavy search is used for research/deep/current/comparison/high-risk
flows while fallback providers remain available.

Fetch defaults to policy-first / quality-first routing. GitHub repo URLs route
through repository-aware enrichment before generic extraction; ordinary pages
prefer Firecrawl when configured, then fall back through Jina, Exa, Tavily, and
TinyFish. Use `fetch --profile cheap` only when the user explicitly wants a
low-cost or zero-key Jina-first sanity check.

### 可选的 JEV 研究模式

在当前配置文件增加顶层 `jev` 对象，v1、v2 格式均支持：

```json
"jev": {
  "apiURL": "https://api.typesafe.ai/v1",
  "apiKey": "YOUR_TYPESAFE_API_KEY",
  "model": "jev-latest",
  "timeoutSec": 15,
  "answerCheck": false
}
```

```bash
sourcemux --config ./sourcemux.json research "比较两个库的维护现状" --mode jev --depth standard --json
sourcemux --config ./sourcemux.json smart-answer "比较两个库的维护现状" --mode jev --depth standard --json
sourcemux --config ./sourcemux.json search "最新规范变更" --answer-check --json
```

省略 `--mode` 时仍使用固定研究流程；普通 `search` 默认关闭语义质量检查（`answerCheck=false`），可用 `--answer-check` / `--answer-check=false` 单次覆盖。JEV 从已配置渠道和已发现 URL 中选择动作，读取正文后判断是否需要补搜。`smart-answer` 仍需独立的 reasoning 配置。

此模式会向 JEV 服务发送问题、候选查询、URL 和正文片段。仅抓取成功的正文进入已读引用；判断基于截断预览，概率不代表答案正确率；普通搜索的标题/摘要检查也不是全文事实核验。预算、错误行为及输出字段见 [JEV 使用说明](JEV.md)。

## 4. Install agent routing skill

User-scope bootstrap defaults the generated skill's config path to
`~/.config/sourcemux/sourcemux.json`. Explicit `--config` still wins.

```bash
sourcemux bootstrap list-agents
sourcemux bootstrap codex claude-code --scope user --dry-run
sourcemux bootstrap codex --scope user
sourcemux bootstrap update codex --scope user
sourcemux bootstrap status --scope user --config-status
```

Without `--write-config`, generated skills are CLI-first and do not tell agents
to call SourceMux MCP tools. Use `--write-config` only when you want SourceMux
to safely merge supported Codex/Gemini/OpenCode MCP client config files:

```bash
sourcemux bootstrap codex --scope user --write-config --dry-run --json
```

The installer never writes provider API keys into agent config; it only passes
the selected config file path to the SourceMux binary. If status reports a
missing/stale binary or config path, reinstall or update the skill instead of
guessing a replacement path. In `--json` output, check:

* `binary_status` / `issues[].code=missing_binary|stale_binary`
* `runtime_config_status` / `issues[].code=missing_config|stale_config`
  (emitted with `--config-status`)
* `scope_status` / `issues[].code=wrong_scope`

`config_status` is the MCP client config entry check; it is separate from the
runtime `--config` file path above. Keep passing one explicit config path; there
is no hidden home or legacy config fallback.

## Optional: add MCP server manually

This is an advanced path for users who explicitly want direct MCP registration
instead of the generated agent routing skill above. It is not required for the
default self-use CLI path or the agent skill path.

Use absolute paths so the MCP client's working directory does not matter:

```json
{
  "type": "stdio",
  "command": "/absolute/path/to/sourcemux",
  "args": ["--config", "/home/you/.config/sourcemux/sourcemux.json"]
}
```

After registration, call `get_config_info` from the MCP client to confirm the
server sees the expected config.

## Development from source

Use this section when you are developing SourceMux from a checkout. Project
scope defaults generated skills to `./sourcemux.json`; it is intentionally
separate from the public user flow.

```bash
git clone https://github.com/500tpig/sourcemux-go.git
cd sourcemux-go
go build -o sourcemux .
./sourcemux --config ./sourcemux.json setup --non-interactive \
  --api-url "https://your-grok-compatible-endpoint.example/v1" \
  --api-key "sk-your-key" \
  --model "grok-4.20-fast" \
  --json
./sourcemux --config ./sourcemux.json doctor --json
./sourcemux bootstrap codex --scope project --binary "$(pwd)/sourcemux"
./sourcemux bootstrap status --scope project --config-status
```

If you are migrating from `grok-search`, use `sourcemux` for new commands and
rename `grok-search.json` to `sourcemux.json` or pass the old file explicitly
with `--config`.
