# mini-ci

A small continuous integration runner in Go. Describe a project's checks in a YAML file, and mini-ci runs them in the right order, several at a time, each in its own clean copy of the project. It keeps the logs and shows every run in the browser. This repository's own CI is mini-ci running [its own pipeline](minici.yml).

![A run in the web view: the lint job failed, the tests passed, and package was skipped because of lint](docs/run.png)

## Try it

You need Linux or macOS and [Go 1.25](https://go.dev/dl/) or newer.

```bash
go build -o minici ./cmd/minici
cd examples/shop
../../minici run
```

```text
run 1: shop, 6 jobs
  running   build
  running   lint
  passed    lint  0s
  passed    build  10ms
  running   over-budget
  running   test (ITEM=milk)
  running   test (ITEM=sugar)
  failed    over-budget  0s  (step "Look for items at 500 or more": exit status 1)
  passed    test (ITEM=milk)  10ms
  passed    test (ITEM=sugar)  10ms
  running   package
  passed    package  10ms
run 1 passed in 60ms
```

`over-budget` failed but is marked `allow_failure`, so the run still passed. See it all in the browser with `../../minici serve`.

## A pipeline file

```yaml
name: shop
env: { CURRENCY: KES }
secrets: [DEPLOY_TOKEN]        # taken from your environment, and shown as *** in logs

jobs:
  build:
    steps:
      - make
      - name: Pack the assets  # a step can have a name of its own
        run: tar czf assets.tgz assets
    artifacts: [assets.tgz]    # handed on to every job that needs this one

  test:
    needs: [build]
    matrix:                    # one job for each combination
      DB: [sqlite, postgres]
    timeout: 5m
    retries: 1
    steps:
      - ./test --db "$DB"

  style:
    allow_failure: true
    steps: [./lint]
```

Each step is a shell command run with `sh -e`; the first one to fail ends the job. Steps also get `CI`, `MINICI_RUN`, `MINICI_JOB` and `MINICI_COMMIT`.

## Commands

| Command | What it does |
|---|---|
| `minici run` | Runs the pipeline. Ends with an error if it fails, so a git hook or another script can act on it. |
| `minici run -job test` | Runs one job and what it needs. |
| `minici plan` | Shows what would run, and in what order. |
| `minici log 3 test` | Prints a log from run 3. |
| `minici serve` | Shows all the runs at http://127.0.0.1:8090. A run in progress updates by itself. |

To check every push before it leaves your computer, put `minici run` in `.git/hooks/pre-push`.

## How it works

```text
internal/pipeline   reads the file, finds mistakes and loops, expands matrices, orders the jobs
internal/runner     runs jobs side by side in separate copies, with time limits and retries
internal/store      keeps runs as plain files in .minici/runs
internal/web        the pages in the browser
cmd/minici          the command line
```

- **A job starts the moment everything it needs has passed.** It doesn't wait for a whole stage. If something it needs failed, it's skipped, and so is everything after it.
- **Jobs can't get in each other's way.** Each one works in its own copy of the project, without `.git`. What one job makes reaches another only as an artifact.
- **Stopping means stopping.** Each step runs in its own process group. When a job goes over its time limit, or you press Ctrl+C, everything the step started is ended too, including programs it left in the background.
- **Secrets stay out of the logs**, even when a program prints half of one and then the other half.
- **All mistakes at once.** A pipeline with three errors reports all three, and jobs that wait for each other are shown as a loop: `test → build → test`.

![The list of runs](docs/runs.png)

Open a job to read its log:

![The log of the lint job, naming the line with the bad price](docs/log.png)

## What it isn't

Jobs run as you, on your computer, not in containers. Only run pipelines you trust. The web view has no sign-in, so it listens on this computer only unless you tell it otherwise.

## Tests

```bash
go test -race ./...
```

They run real pipelines and check ordering, matrices, artifacts, skipping, retries, cancelling, hidden secrets, that four half-second jobs finish together, and that nothing a step left in the background outlives it.

## Licence

MIT
