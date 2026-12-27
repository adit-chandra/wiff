# Wiff

Get a wiff of what changed. Wiff walks you through a Git change by behavior, shows the original code behind each decision, and calls out potential regressions and missing tests.

The name is the point: a review should let you smell the changes that matter before you read every line. Wiff leads with the most salient behavior, keeps routine edits out of the way, and puts what smells off where you will catch it.

![A Wiff report on a small demo change. It explains the new pagination, then flags an export that never ends and a test that cannot catch it.](docs/review.png)

## Start

Clone this repository and build with Go 1.24+, Git and [Bun](https://bun.sh/) for the diff renderer. Install and sign in to [Codex](https://developers.openai.com/codex/noninteractive/), [Claude Code](https://code.claude.com/docs/en/cli-reference), or both. Wiff runs these official command-line clients with whichever sign-in you have set up. See [Sign-in and billing](#sign-in-and-billing).

```sh
git clone https://github.com/adit-chandra/wiff.git
cd wiff
mkdir -p ~/.local/bin
go generate ./...
go build -trimpath -o ~/.local/bin/wiff .
wiff --doctor
```

With [just](https://github.com/casey/just), `just install` does the same. Set `WIFF_BIN_DIR` to install elsewhere. Run `just` to list the other recipes.

For a quick try without Bun, `go install github.com/adit-chandra/wiff@latest` builds a version that shows plain diffs without syntax colors.

Wiff is developed on macOS. CI also runs the tests on Linux. Windows is untested.

`go generate` bundles [Pierre Diffs](https://diffs.com/) and its syntax grammars for embedding in the Go binary. At review time Wiff runs the bundle locally with Node.js 22+ or, if Node is absent, Bun. No packages are fetched during a review. A Go-only build without the bundle or a machine without a runtime can still display plain diffs.

Run these from the repo you want to review. Put flags before the revision.

```sh
wiff HEAD                                    # latest commit vs first parent
wiff --provider claude --staged              # HEAD vs index
wiff --provider codex -w                     # index vs tracked working files
wiff --verbose --no-cache HEAD               # watch a fresh review as it runs
wiff --provider both --html review.wiff.html main...HEAD
wiff -i main...HEAD                          # explore interactively
wiff --ask 'Which tests would fail before this?' HEAD
wiff --show H3 main...HEAD                   # inspect one hunk offline
wiff --json --context pr.txt v1..v2 > review.json
git diff | wiff --stdin                      # patch only
```

With a terminal, bare `wiff` reviews HEAD. With piped input and no revision, it reads a patch. `A..B` compares the endpoints directly. `A...B` compares the merge base to B. A root commit uses an empty base. Use `--context` for a text file containing the PR description, issue, or acceptance criteria. Wiff does no remote PR lookup.

## Inference

| Provider | First review | Audit |
|---|---|---|
| `auto` (default) | First signed-in client, Codex first | Same client, fresh invocation |
| `codex` | Codex | Codex |
| `claude` | Claude Code | Claude Code |
| `both` | Codex | Claude Code |

Set `WIFF_PROVIDER` for a persistent preference. `--model` selects the review model. A single-provider audit inherits it. In dual mode Claude uses its default. `--audit-model` overrides either. The auditor reads the draft and source and can correct the whole review. `--fast` skips the audit for single-provider use. Wiff stops on inference failure. It never retries a failed call on a different account.

For large changes the first client plans investigations by behavior, so a caller and its tests can be read together. Wiff checks the assignment, bounds oversized tasks at hunk boundaries, and runs up to `--jobs` investigations at once (default 2). The last client orders the groups and checks interactions. Wiff rejects dropped or duplicated groups. Even fast mode may make multiple calls for planning, synthesis and validation repairs. The default review deadline is 15 minutes. Use `--timeout 30m` to change it.

### Sign-in and billing

| Client | Subscription | API key |
|---|---|---|
| Codex | `codex login` | `CODEX_API_KEY` or `codex login --with-api-key` |
| Claude Code | `claude auth login` | `ANTHROPIC_API_KEY` |

An exported key takes priority over a saved login, so usage is billed to the key. Unset it to use your subscription. `wiff --doctor` shows the sign-in each client reports and any gateway set with `ANTHROPIC_BASE_URL`. Each review prints the same before starting.

Claude Code can also use its own gateway and cloud provider settings, such as `ANTHROPIC_BASE_URL` or `CLAUDE_CODE_USE_BEDROCK`. Choose a model with `--model`, since Wiff ignores `ANTHROPIC_MODEL`. An `apiKeyHelper` in your user settings doesn't work, even if `--doctor` reports it, because Wiff runs Claude Code without those settings.

Wiff reads no credential files itself. It passes each client a limited environment containing only that client's credentials, and has Codex withhold variables named like keys, secrets or tokens from the commands it runs. Provider policies, usage limits and extra usage settings still apply. Sign-in alone cannot establish the billing of an individual request.

Tested on macOS with codex-cli 0.180.0 and Claude Code 2.1.358. Older versions may lack required flags.

## Reading a review

In a terminal, a review starts with every concern, most severe first, followed by a short walkthrough. Unresolved changes and small primary hunks appear inline, with long unchanged lines clipped. Longer hunks are listed with their file and size, and extra source ranges as `file:lines`. Open one hunk with `--show H3`, or use `--full` to expand every primary hunk and source excerpt and append the original patch. Redirected output always includes the primary hunks and excerpts. Supporting work and mechanical repetition stay available by ID and expand in the standalone HTML report. In `-i`, enter a hunk ID, `/diff`, `/quit`, or a question. Follow-ups use the first client, the same snapshots, and up to four previous exchanges. Questions require a hunk or a valid source range.

Color terminals and HTML reports show unified diffs with old and new line numbers, syntax colors and highlights on changed words. Wiff checks the rendered lines against each original hunk and falls back to the source text if they differ. Use `NO_COLOR=1` for plain terminal output. Redirecting `--show` also prints the original hunk without styling.

Progress and errors go to stderr. In a color terminal, each active job has a live row with its elapsed time. Snapshots show entries processed, bytes read and files reused. Provider jobs show activity and tool counts. After 15 seconds without an update, Wiff shows the quiet time and remaining deadline. A check mark means the step succeeded. Retries, failed checks and timeouts stay visible. Redirected stderr and `NO_COLOR=1` use plain lines with updates every 15 seconds during long steps.

Add `--verbose` to follow agent messages, commands, file reads, searches and validation details as they happen. Each event identifies the provider and stage, including the job number for parallel reviews. Tool output previews show up to three lines and may include sensitive source. Wiff doesn't cache the transcript. Use `--no-cache` to watch a fresh run.

`--json` writes one indented report to stdout with revisions, patch, hunks, groups, findings, source excerpts, clients and any test results. To list concerns and their evidence IDs, run

```sh
jq '.groups[].findings[] | {severity, concern, evidence}' review.json
```

Wiff checks that every hunk belongs to exactly one category in one group, each finding cites hunks in its group, and each extra citation resolves to real source lines. It renders the evidence itself. These checks cannot prove model judgments or ensure all bugs were found. Successful reviews exit zero even if concerns or failing tests are reported. A failed review exits nonzero.

## Optional test evidence

```sh
wiff --image python:3.12-alpine --test 'python -m unittest discover' HEAD
```

Use a trusted, already-local Docker image containing the dependencies and standard shell tools. The command runs once per side on a writable temporary copy. Docker has networking disabled, a read-only root, a read-only snapshot mount, a 768 MiB temporary filesystem, 1 GiB memory, two CPUs and a PID limit. Each result includes the exit status and last 4 KiB of combined output. Docker setup errors abort the review. No test command runs automatically. Test runs bypass the cache.

## Data and limits

See the [security policy](SECURITY.md) before reviewing code you don't trust.

- In repo mode Wiff builds both versions in temporary directories from regular Git blobs. Untracked files, symlink targets, submodule contents and smudge filters are excluded. Git clean filters may run when collecting `-w`. Use trusted repositories. When the path, contents and mode match, Wiff shares read-only files between the two temporary snapshots using hard links. Filesystems without hard links need space for two full copies.
- The review client can inspect tracked files from both revisions, recent commit subjects, supplied context and test output. Selected content goes to the chosen providers. Read-only client settings and the review guide are not a filesystem isolation boundary. For a smaller input, pipe a reviewed text patch. Piped mode supplies no checkout or history and cannot run tests.
- Git and ordinary unified text diffs are supported. Select one parent for combined merge diffs. File operations and binary change markers can be reviewed as metadata. Binary contents and non-UTF-8 patches are unsuitable for text review.
- Reports may contain sensitive source. HTML is self-contained, uses no scripts and requires a new path. JSON goes to stdout. The local cache stores review text and assignments in the OS user cache under `wiff`. Its key includes revisions, patch, context, guide, schema, clients and model selections. Cached citations are checked again. Use `--no-cache`, or set `WIFF_CACHE` to a private directory or the empty string to disable caching.
- The [agent skill](skills/wiff/SKILL.md) is optional. The [review guide](guide.md) is embedded in the binary. Rebuild after changing it.

## Development

```sh
just check                  # gofmt check, go vet, bundle renderer, go test -race
just test-docker            # sandbox tests, default image alpine:3.21
just eval claude            # live evaluation
just run -i main...HEAD     # build and run from the repo
```

Without just, run the following commands to include the renderer tests.

```sh
go generate ./...
go test -race ./...
go vet ./...
WIFF_TEST_IMAGE=alpine:3.21 go test -count=1 -run 'TestSandbox|TestBehavior'
WIFF_EVAL_PROVIDER=claude go test -count=1 -v -run TestLiveReview
```

Normal tests use local Git fixtures and fake provider executables. The Docker tests need a local image. The opt-in live evaluation consumes provider usage on a synthetic 66-file change and checks that a one-off configuration mistake stays visible and is cited by a finding.

## License

[MIT](LICENSE). Built with [Pierre Diffs](https://diffs.com/) (Apache-2.0).
