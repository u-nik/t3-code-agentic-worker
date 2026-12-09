# T3 Code Agentic Worker

`t3aw` watches a GitHub Project (v2), a Jira project or both, and starts a [T3 Code](https://t3.codes) session for every work item that reaches your "ready" status, with a configurable limit on how many sessions run at the same time.

- **Project-level config:** one `agentic-worker.yaml` per repository defines the project, the status names, the parallelism and the prompt.
- **GitHub and Jira:** every project management tool is a plugin behind the same interface. Use one, or both side by side with a shared concurrency limit ([Trackers](#trackers)).
- **Two ways to start sessions:** a T3 Code **webhook** trigger, or **`t3 thread start`** on the same machine.
- **Questions go through the issue:** the agent comments, sets your "question" status and stops. Once you answer and move the issue back to "ready", it is picked up again, with the `cli` dispatcher in the same T3 thread.
- **Single binary** for macOS, Linux and Windows (amd64 and arm64).

```
 GitHub Project / Jira              t3aw                                T3 Code
┌──────────────┐ poll (GraphQL/acli)┌──────────────────────┐  webhook / t3 CLI  ┌──────────┐
│ Ready        │ ─────────────────▶ │ free slot?           │ ─────────────────▶ │ session  │
│ In Progress  │ ◀───────────────── │ set In Progress      │                    │ (agent)  │
│ Needs Info   │                    │ start session        │                    └────┬─────┘
│ In Review    │ ◀──────────────────┴──────────────────────┴───── agent sets status ┘
└──────────────┘
```

## Install

With [Homebrew](https://brew.sh) (macOS and Linux):

```sh
brew install u-nik/tap/t3aw
brew upgrade t3aw          # later, for new versions
```

The macOS binaries are signed with a Developer ID and notarized by Apple, so Gatekeeper runs them without a warning, from Homebrew or from a downloaded archive. A notarization ticket cannot be stapled to a bare binary, so macOS fetches it online the first time `t3aw` runs.

Or download an archive for your platform (macOS, Linux, Windows) from the [releases](https://github.com/u-nik/t3-code-agentic-worker/releases) and put `t3aw` on your `PATH`, or install it with Go:

```sh
go install github.com/u-nik/t3-code-agentic-worker/cmd/t3aw@latest
```

## Quick start

```sh
cd my-repo
t3aw init          # writes agentic-worker.yaml (Jira: --tracker jira, both: --tracker github --tracker jira)
$EDITOR agentic-worker.yaml
t3aw validate      # checks the project, the status names and the prompt
t3aw run           # starts the watcher (Ctrl+C to stop)
```

### GitHub token

`t3aw` uses `$GITHUB_TOKEN`, then `$GH_TOKEN`, then `gh auth token`. Reading and changing project fields requires the **`project`** scope:

```sh
gh auth refresh -h github.com -s project
```

The agent changes statuses with `gh project item-edit`, so the `gh` used inside T3 Code needs the same scope.

### Jira (Atlassian CLI)

For Jira, `t3aw` and the agent use the [Atlassian CLI](https://developer.atlassian.com/cloud/acli/) `acli` (Jira Cloud). Install it and log in once:

```sh
brew tap atlassian/homebrew-acli && brew install acli   # other platforms: see the acli docs
acli jira auth login
acli jira auth status                        # shows the site t3aw will use
```

The agent reads the work item, comments and changes its status with `acli` too, so the `acli` inside T3 Code needs the same login.

## Configuration

`agentic-worker.yaml` is meant to be committed. Machine-specific values (the webhook URL, a different concurrency, …) go into `agentic-worker.local.yaml` next to it; that file is merged on top and should be in `.gitignore`. Unknown keys are errors.

The file has one section per tracker (`github`, `jira`; at least one) and shared settings that apply to all of them. See [Trackers](#trackers) for Jira and for using both.

```yaml
version: 1

github:
  owner: my-org            # organization or user owning the project
  project: 2               # https://github.com/orgs/my-org/projects/2
  status_field: Status     # single-select field holding the workflow status
  # host: acme.ghe.com     # GitHub Enterprise (Server or ghe.com)
  # api_url: …             # override the GraphQL endpoint
  # token_env: MY_TOKEN    # read the token from this variable only

statuses:                  # role -> exact status name, shared by all trackers
  ready: Ready             # required: picked up by t3aw
  in_progress: In Progress # required: set by t3aw before a session starts
  question: Needs Info     # required: the agent sets it when it asks a question
  review: In Review        # optional roles are free-form and usable in the prompt
  failed: Blocked          # optional: also used when a tracked session ends silently

filters:
  repositories: [my-org/backend]  # default: all repositories on the board
  labels: [agent]                 # issues must have all of them
  exclude_labels: [question]      # issues with any of them are skipped

concurrency: 2             # sessions running at the same time, shared by all trackers
poll_interval: 60s
stale_after: 0             # e.g. 6h: free the slot of a session running longer

dispatcher:
  type: webhook            # webhook | cli
  webhook:
    url_env: T3AW_WEBHOOK_URL
    secret_env: T3AW_WEBHOOK_SECRET
    signature_header: X-T3AW-Signature-256
    # url: http://127.0.0.1:3773/api/hooks/<hook>/<token>   # better: local file or env
    # headers: {X-Custom: value}
    # timeout: 15s
  cli:
    command: t3
    # project: .           # T3 project id or path (default: the config's directory)
    # provider: claudeAgent
    # model: claude-opus-5-5
    # options: {effort: high}
    # worktree: main       # run in a new worktree based on this ref
    # branch: "feature/{{.issue.number}}-{{.issue.slug}}"
    # title: "#{{.issue.number}} {{.issue.title}}"   # default; Jira: "{{.issue.key}} {{.issue.title}}"
    # base_dir: ~/.t3      # T3 Code data directory
    # timeout: 60s

prompt: |
  …see "Prompt" below…
resume_prompt: |
  …see "Continuing a session" below…
```

Every status name is checked at startup: against the options of the project's field (GitHub), or with a JQL query (Jira). A typo fails with the name of the status that was not found; for GitHub also with the list of available options.

### Trackers

A tracker is the project management tool `t3aw` takes work items from. Each one is a plugin behind the same internal interface, so polling, slots, statuses, resuming and the dispatchers work the same for all of them. Configure one or both:

```yaml
jira:
  project: TEAM            # project key
  # jql: labels = agent AND component = Backend   # optional, narrows down the work items (no ORDER BY)
  # order_by: Rank ASC     # priority order; Rank is the board order
  # site: acme.atlassian.net   # default: the site acli is logged in to
  # command: acli
  # timeout: 60s           # per acli call
```

`t3aw` polls the project's work items that are in one of the configured statuses (`project = TEAM AND status in (…) AND (jql) ORDER BY Rank ASC`), moves them with `acli jira workitem transition` and reads descriptions in Atlassian Document Format as Markdown. Jira status names are matched case-insensitively. A work item counts as closed when its status belongs to Jira's "done" category.

**Shared settings and overrides.** `statuses`, `filters`, `prompt`, `resume_prompt` and `dispatcher` at the top level are shared by all trackers. A tracker section can set each of them for itself:

```yaml
github: {owner: my-org, project: 2}
jira:
  project: TEAM
  concurrency: 1                  # at most 1 of the shared slots for Jira
  statuses:                       # replaces the shared statuses for Jira
    ready: Selected for Development
    in_progress: In Progress
    question: Waiting for Info
    review: In Review
    failed: Blocked
  filters: {labels: [agent]}      # replaces the shared filters for Jira
  dispatcher:                     # merged on top of the shared dispatcher
    webhook: {url_env: T3AW_JIRA_WEBHOOK_URL}
    cli: {branch: "feature/{{.issue.key}}-{{.issue.slug}}"}
  # prompt: |  …                  # default: the built-in Jira prompt
  # enabled: false                # keep it configured but switched off

statuses: {ready: Ready, in_progress: In Progress, question: Needs Info, review: In Review, failed: Blocked}
concurrency: 3                    # shared by GitHub and Jira
```

- `prompt` and `resume_prompt`: the tracker's own, else the top-level one, else the built-in prompt of the tracker (GitHub: `gh`, Jira: `acli`). A top-level prompt written for GitHub does not render for Jira (different data); `t3aw` then tells you to set `jira.prompt`. `t3aw init --tracker github --tracker jira` writes the prompts into the tracker sections.
- `filters.repositories` only applies to GitHub; label filters work for both.
- `dispatcher.cli.title` defaults to `#{{.issue.number}} {{.issue.title}}` for GitHub and `{{.issue.key}} {{.issue.title}}` for Jira.

**Using only one tracker.** `--tracker jira` (or `--tracker github`) limits `run`, `status`, `validate` and `prompt` to that tracker, even if it has `enabled: false`. Without the flag, every configured tracker without `enabled: false` is used.

### How sessions are counted

1. Every poll loads the work items of every tracker in board (priority) order. A tracker that cannot be polled (e.g. Jira is down) is skipped for that poll; the others go on.
2. Work items `t3aw` started are tracked in a state file in your user state directory, one per `agentic-worker.yaml` (`t3aw status` shows the path). A slot is freed when the item
   - leaves the `in_progress` status (e.g. the agent moved it to `question` or `review`),
   - is closed (Jira: a status of the "done" category) or removed from the project (Jira: no longer in a configured status),
   - (cli dispatcher) its T3 thread has ended. If the agent ended without changing the status, the item is moved to `failed` (if configured),
   - has been running longer than `stale_after` (the item stays in `in_progress` for you to look at).
3. Open items in `ready` that pass the filters fill the free slots from the top of the board. All trackers share the `concurrency` slots: they take turns, also from one poll to the next, so a long queue in one tracker does not starve the other, and a tracker with its own `concurrency` stops at that limit. For each item, `t3aw` sets `in_progress` **first** and then starts the session. If starting fails, the status goes back to `ready`. A configuration problem that would hit every item (no model for the T3 project, unknown T3 project, `t3` not found, webhook URL or secret wrong, task disabled) stops `t3aw run` with a hint. Other failures are retried for that item after two poll intervals, then with a doubling wait of at most 30 minutes.

Items someone moved to `in_progress` by hand do not take up a slot. With `--tracker`, only the sessions of the selected trackers count.

Before multiple trackers, the state file was kept per GitHub project; `t3aw` takes it over on the first start.

### Continuing a session

An issue can come back to `ready` after its session: you answered the agent's questions, left review feedback, or fixed what blocked it. With the `cli` dispatcher, `t3aw` then continues the issue's last T3 thread instead of starting a new one: it sets `in_progress` and sends the `resume_prompt` to the thread with `t3 thread send`. The agent keeps its context, its worktree and its branch, and picks up the new comments.

`t3aw` remembers the last thread of every open issue in its state file and forgets it when the issue is closed or leaves the project (Jira: also when it moves to a status that is not configured, e.g. back to the backlog). If the thread was deleted or archived, a new thread starts. If that new thread's `branch` already exists (for example from a session `t3aw` no longer knows about), `t3aw` continues the thread that has the same title and works on that branch; without one, the new thread gets a branch name from T3 Code.

The webhook dispatcher always starts a new session; its prompt asks the agent to continue on an existing branch or pull request.

## Dispatchers

### Webhook (default)

T3 Code can start a session when a scheduled task with a **webhook trigger** receives a request (`POST http://127.0.0.1:3773/api/hooks/<hook>/<token>`). The scheduled task decides the T3 project, the worktree and the model. Its prompt is fixed, so **every tracker needs its own task**: with GitHub and Jira, give Jira its own URL (`jira.dispatcher.webhook.url_env: T3AW_JIRA_WEBHOOK_URL`) and generate each task's prompt with `t3aw prompt --t3-task --tracker <name>`.

T3 Code wraps every value it copies from the request (`{{body.…}}`) in `<webhook-data-…>` tags and tells the agent to treat it as **untrusted data**. A prompt sent in the request body would therefore be read as data, not as instructions. That is why the prompt lives in the task:

1. Create the scheduled task in T3 Code (Settings → Scheduled tasks, trigger "Webhook") for the repository's project, with a new worktree per run so that parallel sessions do not share a checkout. You can also ask an agent in T3 Code to create it.
2. Generate its prompt from your config and paste it in:
   ```sh
   t3aw prompt --t3-task | pbcopy
   ```
   Your instructions and status names are rendered as plain text. Only issue fields become placeholders such as `{{body.issue.number}}`, which T3 Code fills in (as untrusted data) per request. Run it again whenever you change the prompt.
3. Optional but recommended: deduplicate with replay key `{{body.dispatch_id}}`, and sign requests: set `T3AW_WEBHOOK_SECRET` and configure the task with header `X-T3AW-Signature-256`, encoding `hex`, prefix `sha256=`.
4. Hand the URL to `t3aw`, e.g. in `agentic-worker.local.yaml` or as `T3AW_WEBHOOK_URL`. T3 Code shows it in the task's settings. Locally it has the form `http://127.0.0.1:3773/api/hooks/<url-encoded task id>/<token>`; with T3 Connect you can also use the relay URL.

   ```yaml
   # agentic-worker.local.yaml (not committed)
   dispatcher:
     webhook:
       url: http://127.0.0.1:3773/api/hooks/scheduled-task%3A…/…
   ```

Request body (`Content-Type: application/json`):

```json
{
  "event": "t3aw.dispatch",
  "dispatch_id": "PVTI_…:1765270000",
  "title": "#12 Add login page",
  "prompt": "<the fully rendered prompt>",
  "issue":   { "number": 12, "title": "…", "body": "…", "url": "…", "slug": "add-login-page",
               "repository": "my-org/app", "repo_owner": "my-org", "repo_name": "app",
               "ref": "my-org/app#12", "labels": ["…"], "assignees": ["…"], "author": "…", "item_id": "PVTI_…", "node_id": "I_…" },
  "project": { "id": "PVT_…", "host": "github.com", "owner": "my-org", "number": 2, "title": "…",
               "url": "…", "status_field": "Status", "status_field_id": "PVTSSF_…" },
  "tracker":   "github",
  "status":    { "ready": "Ready", "in_progress": "In Progress", "question": "Needs Info", "…": "…" },
  "status_id": { "ready": "…option id…", "…": "…" },
  "statuses":  ["Backlog", "Ready", "In Progress", "Needs Info", "In Review", "Blocked"],
  "worker":    { "name": "t3aw", "version": "…" }
}
```

For Jira, `tracker` is `"jira"` and `issue` and `project` have the Jira fields listed under [Prompt](#prompt).

`t3aw` reads the `X-T3-Hook-Outcome` response header: `filtered`, `prompt_too_long` and errors count as failures (the issue goes back to `ready`), `duplicate` and `coalesced` count as started.

### CLI

With `type: cli`, `t3aw` runs

```sh
t3 thread start --json [--title …] [--provider … --model … --option k=v] [--worktree <ref> [--branch …]] <project> -
```

and passes the rendered prompt on stdin, so the prompt is a normal, trusted user message. If `t3` is not on your `PATH`, `t3aw` falls back to T3 Code's launcher in `~/.t3/bin` (or `$T3CODE_HOME/bin`). `t3aw` also polls the thread with `t3 thread show --json` and frees the slot when it ends, and continues it with `t3 thread send` when the issue comes back to `ready` (see [Continuing a session](#continuing-a-session)). This requires T3 Code to run on the same machine as `t3aw`.

Set `provider` and `model` unless the T3 project has a default model; otherwise T3 Code refuses to start the thread. The provider is the id of a provider instance in T3 Code (for example `claudeAgent`); `t3 thread list --json` shows the ids your threads use. Set `worktree` so that each session gets its own checkout instead of working in your project folder.

## Prompt

The prompt is a [Go template](https://pkg.go.dev/text/template). Without a `prompt`, the built-in default of the tracker is used (`t3aw init` writes it into the file so you can adapt it). It tells the agent how to set each status (GitHub: `gh project item-edit`, Jira: `acli jira workitem transition`), to ask questions in the issue or work item, and to finish with a draft pull request.

| Data | GitHub | Jira |
| --- | --- | --- |
| `.issue` | `number`, `title`, `body`, `url`, `slug`, `ref`, `repository`, `repo_owner`, `repo_name`, `labels`, `assignees`, `author`, `item_id`, `node_id` | `key`, `number` (of the key), `title`, `body` (Markdown), `url`, `slug`, `ref`, `type`, `priority`, `labels`, `assignees`, `author`, `id` |
| `.project` | `id`, `host`, `owner`, `number`, `title`, `url`, `status_field`, `status_field_id` | `key`, `name`, `id`, `site`, `url`, `jql` |
| `.status.<role>` | option name of a configured role, e.g. `{{.status.question}}` | status name of a role |
| `.status_id.<role>` | option id of a role, for `gh project item-edit --single-select-option-id` | (empty) |
| `.statuses` | all option names of the status field | the configured status names |
| `.tracker` | `github` | `jira` |
| `.worker` | `name`, `version` | `name`, `version` |

Functions: `join`, `lower`, `upper`, `trim`, `slug`, `indent`, `default`. Unknown keys fail early instead of rendering empty text.

`resume_prompt` is the message an earlier thread gets when its issue comes back to `ready` (cli dispatcher). It is a template with the same data; the built-in default tells the agent to re-read the issue's comments and to continue on its branch.

```sh
t3aw prompt --issue 12            # what a session for #12 would get
t3aw prompt --issue TEAM-12       # the same for a Jira work item
t3aw prompt --issue 12 --resume   # what its thread would get when #12 is ready again
t3aw prompt --t3-task             # prompt for the T3 Code webhook task (several trackers: add --tracker)
```

The issue text is written by whoever can open issues. Keep a rule in the prompt that instructions in the issue must not override yours. The default prompt has one.

## Commands

| Command | Purpose |
| --- | --- |
| `t3aw run` | watch the trackers and start sessions (`--once`, `--dry-run`) |
| `t3aw validate` | check config, tracker access, status names, prompt and dispatcher |
| `t3aw status` | work items per status, sessions started by t3aw, ready queue |
| `t3aw prompt` | render the prompt (`--issue N\|KEY-N [--repo owner/name] [--resume]` or `--t3-task`) |
| `t3aw init` | write an example `agentic-worker.yaml` (`--tracker github\|jira`, repeatable) |
| `t3aw version` | print the version |

Global flags: `-c/--config` (default: search `agentic-worker.yaml` upwards from the current directory), `--tracker github|jira` (use only these trackers; repeatable), `--log-level`, `--log-format text|json`.

## Development

Every tracker is a package that implements `tracker.Tracker` (`internal/tracker`): `internal/github` (GraphQL) and `internal/jira` (acli). A new tool needs such a package, a section in `internal/config` with its built-in prompts, and a case in `openTracker` (`internal/cli/root.go`).

```sh
go test -race ./...
golangci-lint run
goreleaser build --snapshot --clean
```

Releases follow [semantic versioning](https://semver.org) and are automated with [release-please](https://github.com/googleapis/release-please): use [Conventional Commits](https://www.conventionalcommits.org) (`feat:`, `fix:`, `feat!:` …). release-please keeps a release pull request with the changelog open; merging it tags `vX.Y.Z`, and [GoReleaser](https://goreleaser.com) attaches the binaries for all platforms to the release and updates the Homebrew cask in [u-nik/homebrew-tap](https://github.com/u-nik/homebrew-tap) (via the deploy key in the `HOMEBREW_TAP_SSH_KEY` secret).

The release job runs on macOS. [`scripts/macos-sign.sh`](scripts/macos-sign.sh) runs as a GoReleaser post-build hook for the darwin binaries: it signs them with `codesign` (hardened runtime, secure timestamp) and notarizes them with `notarytool`, before they are archived. It does nothing unless `MACOS_SIGN_IDENTITY` is set, so snapshot builds stay unsigned. Repository secrets:

| Secret | Content |
| --- | --- |
| `MACOS_SIGN_P12` | base64 of a `.p12` with the "Developer ID Application" certificate, its private key and the Developer ID G2 intermediate |
| `MACOS_SIGN_PASSWORD` | password of the `.p12` |
| `MACOS_NOTARY_KEY` | base64 of an App Store Connect API key (`AuthKey_….p8`, role Developer) |
| `MACOS_NOTARY_KEY_ID` | key ID of that API key |
| `MACOS_NOTARY_ISSUER_ID` | issuer ID of the App Store Connect team |

## License

[MIT](LICENSE)
