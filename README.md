# observo

CLI for pushing CI test runs, coverage, and live test status to [Observo](https://observoai.co).

[![Release](https://img.shields.io/github/v/release/observo-ai/observo-cli)](https://github.com/observo-ai/observo-cli/releases)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)

## Install

| Channel | Command |
|---|---|
| **curl** | `curl -fsSL https://cli.observoai.co/install \| bash` |
| **Homebrew** | `brew install observo-ai/tap/observo` |
| **npm** | `npm install -g @observo-ai/cli` |
| **Docker** | `docker run --rm ghcr.io/observo-ai/observo-cli:latest --version` |
| **Go** | `go install github.com/observo-ai/observo-cli@latest` |
| **Binary** | Download for your OS/arch from [Releases](https://github.com/observo-ai/observo-cli/releases) |

Verify:

```bash
observo --version
```

### Pinned version

The curl installer accepts `--version`:

```bash
curl -fsSL https://cli.observoai.co/install | bash -s -- --version v0.7.1
```

Other channels follow each tool's native pinning (`brew install observo-ai/tap/observo@0.7.1`, `npm install -g @observo-ai/cli@0.7.1`, `ghcr.io/observo-ai/observo-cli:v0.7.1`).

## Usage

```text
observo <command> [global flags]

COMMANDS:
  version                  Print version, commit, build date
  help                     Show this help
  doctor                   Diagnose the repo's Observo integration (grounding ladder L0–L3)
  run create               Create a TestRun from a regression plan
  run finish               Mark a run passed/failed/aborted
  run case add             Attach cases to a run by short code (pre-attach before writeback)
  run case set             PATCH a run-case status (+ optional --comment) by short code
  run case step set        Update a single step's status within a run case
  run attach               Upload an artifact (junit, lcov, html, ...) to a run
                           or a specific run-case (--case / --code)
  run pipeline-layer set   Set aggregate stats + attachment IDs for a CI layer
  run import --from playwright <dir>
                           Bulk post-mortem import of a Playwright results dir
                           (cases, steps, video/trace/screenshot, plus extracted
                           console.json / network.json / failure.json). See
                           "Importing Playwright runs" below.
  plan resolve             Read a plan → emit short codes or Playwright --grep regex

GLOBAL FLAGS:
  --api-key string    Observo API key (overrides $OBSERVO_API_KEY)
  --base-url string   Observo API base URL (overrides $OBSERVO_BASE_URL)
  --json              emit machine-readable JSON instead of human text
  --verbose           log HTTP requests/responses to stderr

ENV:
  OBSERVO_API_KEY   Account-scoped API key (required for any HTTP subcommand).
                    Create one at https://app.observoai.co/settings/api-keys.
  OBSERVO_BASE_URL  API base URL (default: https://api.observoai.co).
                    Override for self-hosted / staging.
```

## Diagnosing setup — `observo doctor`

`observo doctor` answers "what do I still need to configure?" in one command,
instead of reading docs or opening PRs. It prints the **grounding ladder** — the
same L0–L3 levels the [Coverage-Truth Verdict](https://observoai.co/docs) reports
on your PRs — with ✅/❌ per rung and, for the first failing one, the single exact fix:

```text
🩺 observo doctor — ACME

🧭 Grounding: Level 1 of 3 (project-grounded)

  ✅ L0 code-only          Coverage-Truth Verdict workflow present …
  ✅ L1 project-grounded   project resolved: ACME (Acme Web) — via $OBSERVO_PROJECT
  ❌ L2 execution-verified latest CI run has no coverage evidence …
  ⬜ L3 e2e-traced         requires Level 2 (coverage evidence) first

🔦 Next (to reach Level 2): Have the Observo pipeline attach coverage profiles + junit …
```

| Level | Reached when | Unlocks |
| --- | --- | --- |
| **L0** code-only | a Coverage-Truth Verdict workflow is present | diff + static test read on every PR |
| **L1** project-grounded | the project resolves (see below) + a valid API key | managed-case checks, cross-PR memory, verdict writeback |
| **L2** execution-verified | the latest CI run attached coverage evidence | backend `COVERED` proven by a real run (catches skipped / `-short` tests) |
| **L3** e2e-traced | the latest CI run has a Playwright layer | UI behaviours verified end-to-end |

- **Read-only** — doctor never mutates your repo or your Observo data (every call is a GET).
- **Exit code reflects health** — `0` when fully grounded, non-zero otherwise, so it
  runs as a CI preflight step. Gate at a lower rung with `--min-level N` (e.g.
  `observo doctor --min-level 1` to require only project grounding).
- **Project resolution** (same order the verdict uses): `--project` →
  `$OBSERVO_PROJECT` → `$OBSERVO_PROJECT_CODE` (deprecated) → the sole project in
  the account.
- Needs only your repo + an API key — **no local checkout of Observo** required.

```bash
observo doctor                     # human ladder, exit 0 only when fully grounded
observo doctor --json              # machine-readable report for CI
observo doctor --min-level 1       # preflight: pass once the project is grounded
observo doctor --project ACME      # ground against a specific project code
```

## Importing Playwright runs

After `npx playwright test` finishes, `observo run import --from playwright <dir>`
walks the test-results directory, parses `results.json` (the Playwright JSON
reporter), and uploads everything per run-case to Observo. Designed as a
post-mortem complement to the live `@observo/playwright-reporter` — either
works in isolation; both against the same run is safe (last writer wins).

### Prerequisites

Enable Playwright's JSON reporter so a parseable `results.json` is written:

```ts
// playwright.config.ts
export default defineConfig({
  reporter: [
    ['list'],
    ['json', { outputFile: 'playwright-report/results.json' }],
  ],
});
```

### Usage

Replace `WEB` with your own project code (the short prefix shown in
your Observo dashboard, e.g. `WEB`, `MYAPP`, `CHECKOUT`):

```bash
# 1. Pre-create the run (carries CI metadata: commit, branch, actor, …).
observo run create --project WEB --plan REGRESSION

# 2. Run Playwright.
npx playwright test

# 3. Bulk-import everything into the run created in step 1.
observo run import --from playwright ./test-results --run "$RUN_KEY"
```

### Short-code resolution

Each Playwright test maps to one Observo case by its short code (e.g.
`WEB-7`, where `WEB` is your project prefix). The importer looks at three
sources, in order, and stops at the first match:

1. **Explicit tag** `@observo:WEB-7` (recommended — unambiguous):
   ```ts
   test('login redirect', { tag: ['@observo:WEB-7'] }, async ({ page }) => { … });
   ```
2. **Code in test or describe title** (e.g. `test('WEB-7 redirect after submit', …)`).
3. **Code in the attachment directory name** (last-resort fallback for
   suites that don't tag yet — Playwright's auto-generated dir name often
   carries the code, e.g. `login-WEB-7-chromium/`).

Tests with no resolvable code are skipped with a warning; the import does
not fail.

### Step statuses

Each top-level `test.step` is reported as the case's step 1, 2, 3 … in the
order it ran. Nested steps are not numbered.

> **Changed in v0.14.0:** step statuses are now imported from the
> `results.json` that Playwright's own JSON reporter writes. Up to v0.13.0
> the importer only recognised steps carrying a `category` field, which that
> reporter does not write, so it sent no step statuses at all from a real
> report (only case statuses and attachments). After upgrading, the steps of
> your cases get statuses on import.

The case's status always comes from the test's final result (passed,
failed, skipped, or blocked for a timeout or interruption), not from its
steps. A step's own result is still recorded as it was. So a test that
passes after catching a step's error (`test.step(…).catch(…)`) is passed,
with that step recorded as failed. A test that times out during a step is
blocked, with that step recorded as failed.

A skipped test sends no step statuses. Playwright's JSON report gives a step
that ran before `test.skip()` no error, so it would import as passed. A
`test.step.skip(…)` inside a test that did run cannot be told from a passed
step in that report, so it imports as passed.

Shared steps (the step groups in a case's Preconditions) are reported by
their path. A `test.step` whose title starts with a path sets the status of
the shared step at that path in the run case, and takes no step number:

```ts
// tests/support/step-groups/login-and-token.ts
export async function loginAndToken(page) {
  await test.step('P1 Login and token', async () => {
    await test.step('P1.1 Open the sign-in page', async () => { … });
    await test.step('P1.2 Refresh token', async () => { … });
  });
}
```

- A path is an upper-case `P` and dot-separated positions counted from 1
  (`P1`, `P1.2`, `P10.3.1`), followed by a space, a colon or the end of the
  title (`P1.2. Refresh` works too). `Prepare data`, `P2P transfer`,
  `P1-2 …` and lower-case `p1.2 …` are ordinary step titles.
- P-steps are found at any depth, including inside a numbered step.
  Playwright's JSON reporter leaves out steps run in hooks (`beforeEach`,
  `beforeAll`), so a helper called from a hook reports nothing; call it at
  the start of the test instead.
- A P-step with a P-step under its own path inside it (`P1` around `P1.2`)
  is a group: its status comes from its steps, so only those are sent. A
  P-step around an unrelated path (`P1` calling a `P2` helper) is sent as a
  step, and so is the inner one. A path that is a group anywhere in a test
  is a group for the whole test.
- A group that fails outside its steps (an `expect` in the helper's own
  body), or before any of them ran, is a warning naming the group. No step is
  marked failed for it, because which step was running is not known. The
  case status still says failed.
- A path is a group when any path reported in the test extends it, even
  outside its own step (`P1` and a separate `P1.2`).
- The same path reported twice is sent once, as failed if either failed.
- A path the run case does not have is a warning in the report
  (`precondition_steps_unknown`, `warnings` in `--json`); the import goes
  on. Against a server without shared-step support, the P-steps are counted
  in `precondition_steps_unsupported` with one warning, and everything else
  imports as before.
- A path is a position, so the import checks what is at it before writing
  (new in v0.14.0). It reads the run case's precondition steps and compares
  each P-step's title, without its path and separator, with the step's
  action (its expected result when the action is empty), and a group
  wrapper's title with the group's name. Both sides are normalised as the
  QA toolkit's generated helpers write their titles: every run of
  whitespace becomes one space, the ends are trimmed, and the text is cut
  to 120 characters. So `P1.2 Log in`, `P1.2. Log in`, `P1.2: Log in` and
  `P1.2:Log in` all read as `Log in`.
- If any P-step of a top-level group (`P1` and everything under it, nested
  groups included) does not match, or the run case has no step at its path
  while it has the group, none of that group's statuses is sent. This is
  what happens when a step was inserted, moved or removed in the group and
  the test was not regenerated. Each such group is one warning naming the
  first path that differs and both texts (redacted like every warning), and
  its skipped steps are counted in `precondition_steps_title_skipped`.
  Other groups are sent as usual. A group the run case does not have at all
  is left to the server, which reports each path as unknown. If the run
  case's precondition steps cannot be read (for example, a parametrized
  case), none of its P-steps is sent, with a warning. The read needs the
  run's UUID: the import takes it from the server's answer to the case
  status update, or, when `--run` is a run key and that update failed,
  looks the key up once among the project's runs.
- Warnings quote text written in the dashboard, so terminal control
  sequences (escape sequences, other control characters) are removed from
  everything a warning quotes.
- `--no-precondition-title-check` turns the check off and sends by path
  alone. Use it if your P-step titles differ from the step texts on
  purpose.
- `--dry-run` calls no API, so it cannot read the run case: it prints which
  groups the import will check and lists every P-step as it would be sent.
- `--no-precondition-paths` turns all of this off: every top-level step is
  numbered, whatever its title, nothing is sent by path, and the `--json`
  report has the v0.13.0 keys only (no `precondition_steps_*` or
  `warnings`). Use it if your step titles start with
  `P<number>` for another reason.

### What gets uploaded per failed case

| Artifact            | Source                                                       |
|---------------------|--------------------------------------------------------------|
| `video.webm`        | `result.attachments[]` with name `video`                     |
| `trace.zip`         | `result.attachments[]` with name `trace`                     |
| `screenshot.png`    | `result.attachments[]` (any `image/*` attachment)             |
| `console.json`      | Extracted from `trace.zip` (browser console events)          |
| `network.json`      | Extracted from `trace.zip` (request/response pairs)          |
| `failure.json`      | Shaped from `result.errors[]` + source excerpt               |

`console.json` and `network.json` are machine-readable, so downstream
tools (dashboards, AI failure-analysis agents) can consume them
without binary parsing.

Passed cases skip attachment upload by default — pass `--upload-passed` to
include them.

### Redaction

The default `--redact` regex matches `Authorization`, `password`, `token`,
`api_key`, `bearer`, `secret`. Whole lines containing any match are replaced
with `<redacted by observo>` in `network.json` bodies and `failure.json`
messages. Extend with `--redact '(?i)session_id'` (combined with the default,
not replacing it).

### Dry-run

```bash
observo run import --from playwright ./test-results --run RUN-42 --dry-run
```

Parses the directory and prints the plan (which short codes resolve, which
attachments would upload) without making API calls. No `OBSERVO_API_KEY`
required.

### Extract-only mode

When your CI already runs the Observo Playwright reporter to stream live
status + raw artifacts during the test run, use `--extract-only` to add
just the extracted `console.json` / `network.json` / `failure.json`
artifacts afterwards — without re-updating case status or re-uploading
the video / trace / screenshot files the reporter already pushed.

```bash
observo run import --from playwright ./test-results --run RUN-42 --extract-only
```

Skipped in this mode: case status updates, per-step status updates
(shared-step paths included), raw artifact uploads.

Still uploaded: the extracted `console.json`, `network.json` (from
`trace.zip`), and `failure.json` (from the test's error objects).

Running the default import alongside the live reporter would create
duplicate attachments in the dashboard; `--extract-only` is the clean
composition.

## Bridging JVM suites — `observo jvm`

Links a Kotlin/Java suite (TestNG or JUnit5, usually with Allure) to Observo
cases and writes results back, without rewriting a single test.

Tests link to cases through one canonical key — `observo:<code>` — expressed
with each framework's **native** tagging mechanism. There is no Observo
annotation and no new test-runtime dependency:

```kotlin
@Test(groups = ["observo:PD-101"])          // TestNG
fun `trader creates a wallet`() { … }

@Test @Tag("observo:PD-101")                // JUnit5
fun `trader creates a wallet`() { … }

@TmsLink("PD-101")                          // Allure — fallback join
```

### Prerequisites

Results are read from Allure (`allure-results/`) and/or `testng-results.xml` —
nothing needs to change in how you run tests.

**TestNG suites:** the `groups` join lives in `testng-results.xml`, and Allure
does not carry it. TestNG only writes that file when default listeners are on,
which Gradle leaves **off**:

```kotlin
useTestNG { useDefaultListeners(true) }
```

Without it there is no join — every case resolves untracked and nothing links.

### Usage

Replace `PD` with your own project code.

```bash
# Existing suite → Observo. Dry-run by default; --apply writes.
observo jvm import --from allure-results --testng-results build/reports/tests/test/testng-results.xml \
  --project PD
observo jvm import --from allure-results --project PD --apply

# Observo → new test skeletons, join tag already in place.
observo jvm stub --cases PD-201,PD-202 --out src/test/kotlin/api/pd --framework testng

# After a run: write pass/fail/skip + captured HTTP traffic back.
observo jvm push --from allure-results --plan REGR-MAIN-CI --project PD
```

### Known bugs on failed and skipped tests

If a test already names its bug — `@Issue("PD-742")`, or a `@Link` to a Jira
issue — `push` attaches that bug to the test's run case when the test **failed,
broke or was skipped**, so the run report shows the known cause next to the
result. It is shown only: the run case keeps the status the test reported. A
passed test gets nothing, re-pushing the same run attaches nothing twice, and a
link that is not a Jira issue (a doc, a GitHub issue) is ignored. It needs
`--project` and the project's Jira integration; the issue must be on that Jira
site. A refusal warns and the push carries on. The summary counts them as
`bugs`.

Playwright tests get the same through `run import`: an annotation
`{ type: 'issue', description: 'PD-742' }` (a key or a Jira issue URL) on a
failed, skipped or timed-out test. `--extract-only` writes no status and so
attaches no known bugs — the live reporter's run owns both.

`import` is a **dev-machine operation** — it produces a diff someone has to
commit. Under `CI=true` it refuses `--apply` unless `--allow-ci` is also given.

Order-dependent classes (a shared session, methods ordered by `priority`) are
modelled as one case with N ordered steps by default; `--chain=flat` gives N
cases plus a plan preserving the order.

Gradle users can skip the CLI install entirely — the
[`ai.observo` Gradle plugin](https://github.com/observo-ai/observo-jvm) wraps
these same commands as tasks and writes back automatically after
`./gradlew test`.

## Contributing

Local build:

```bash
go mod tidy
go build -o observo .
./observo --version
```

Issues and PRs welcome at <https://github.com/observo-ai/observo-cli>.

## License

[Apache 2.0](LICENSE)
