# RecoveryLab

[![CI](https://github.com/Wali05/recoverylab/actions/workflows/ci.yml/badge.svg)](https://github.com/Wali05/recoverylab/actions/workflows/ci.yml)
[![Latest release](https://img.shields.io/github/v/release/Wali05/recoverylab)](https://github.com/Wali05/recoverylab/releases/latest)
[![Go Reference](https://pkg.go.dev/badge/github.com/Wali05/recoverylab.svg)](https://pkg.go.dev/github.com/Wali05/recoverylab)
[![MIT license](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

**Find out whether your API creates one order or two when a client retries.**

Your API creates an order and sends `201 Created`, but the reply never arrives. The client retries. RecoveryLab recreates that moment against your local service, then checks what actually changed instead of trusting the status code. It does the same for a client that hangs up mid-request, a burst of identical requests, a reused idempotency key, and a process crash. When something breaks, it says what happened, the likely cause, and what usually fixes it.

It is a single binary with no dependencies. It needs no account, no Docker, and no changes to your code.

![RecoveryLab auditing a service that loses its key when the client disconnects, and explaining the fix](docs/assets/audit.png)

## Contents

- [See it run](#see-it-run)
- [Check your own API](#check-your-own-api)
- [What it checks](#what-it-checks)
- [Based on how real APIs behave](#based-on-how-real-apis-behave)
- [Reports and CI](#reports-and-ci)
- [Tested against real projects](#tested-against-real-projects)
- [How it compares](#how-it-compares)
- [Limits](#limits)
- [Install](#install)
- [Documentation](#documentation)
- [Contributing](#contributing)

## See it run

With [Go 1.23+](https://go.dev/dl/), from a clone of this repository:

```sh
go run ./cmd/recoverylab demo
```

The demo starts its own test servers. Each failure runs twice: against a server that handles it correctly, and against one with a deliberate bug.

![Terminal output of the demo: five failures, each passing on the correct server and caught on the buggy one](docs/assets/demo.png)

The numbers are writes observed over writes expected. `VIOLATION 2/1` means two writes happened where one should have. On the buggy servers a `VIOLATION` is the right answer: it shows the check can catch the bug.

## Check your own API

[Install RecoveryLab](#install) and start your service locally.

**If it serves an OpenAPI document** (FastAPI, Spring with springdoc, ASP.NET Core, and NestJS do), two commands cover every endpoint that creates something:

```sh
recoverylab discover --base http://127.0.0.1:8000
recoverylab audit recoverylab/
```

`discover` finds the document at the usual paths, builds a request body for each `POST` from its schema, and pairs it with the `GET` on the same path to count the effect. It checks its choices against the live service and lists the endpoints it can't handle with the reason. Look over the generated bodies before trusting the verdicts.

**For a single endpoint**, point `init` at the write and at something that shows its effect, such as the list endpoint:

```sh
recoverylab init --url http://127.0.0.1:8080/orders --state http://127.0.0.1:8080/orders --body '{"sku":"book","quantity":1}'
recoverylab audit recoverylab.json
```

Both commands add an `Idempotency-Key` header with a fresh value per run. Useful flags:

| Flag | Use it when |
| --- | --- |
| `--key-header X-Idempotency-Key` | your API uses another name for the key |
| `--no-key` | your API identifies operations some other way |
| `--header 'Authorization: Bearer …'` | the service needs auth |
| `--param id=42` | (`discover`) a path has a parameter |

The result is a plain JSON scenario file you can read, edit, and commit. The [scenario reference](docs/scenarios.md) covers every setting.

## What it checks

`audit` runs every failure that applies to a request:

| Failure | What RecoveryLab does | What it catches |
| --- | --- | --- |
| **Lost response** | Lets the service handle the request, drops the reply, and retries. | A retry that repeats the write, fails, or returns a different ID than the lost reply. |
| **Client timeout** | Sends the request, hangs up without reading the reply, and retries. Backs off while the service answers 409. | A handler cancelled halfway: the effect saved without its key, the key saved without its effect, or a key left locked. |
| **Concurrent duplicates** | Sends 16 identical requests at once, five times over. | A check-then-write race, and duplicates that get a 500 instead of a 409. |
| **Key reuse** | Sends a different body with a key that was already used. | A changed request that is quietly run, or quietly answered with the first result. |
| **Crash after ack** | Kills your process right after a 2xx, restarts it, checks the write survived, and retries. | A success reply sent before the write was durable, and keys that don't survive a restart. |

Every check reads your state before and after and compares the change with what one request should do. The crash check needs a [`service` block](docs/scenarios.md#crash-after-a-successful-response) so RecoveryLab can start your server itself; without one it is skipped and the audit says why.

Each finding comes with an explanation written for the person who has to fix it, and a link to the matching section of [the fixing guide](docs/fixing.md), which shows the whole pattern with PostgreSQL and Go: one table, one transaction, the replay, and the 409. If RecoveryLab couldn't finish (nothing listening, a pointer that doesn't match), it says so and suggests the next thing to try instead of printing a stack trace.

`recoverylab run scenario.json` runs only the failure named in the file, and `--repeat 20` runs it twenty times to catch an intermittent race.

## Based on how real APIs behave

There is no finished standard for idempotency keys. The [IETF draft](https://datatracker.ietf.org/doc/draft-ietf-httpapi-idempotency-key-header/) expired in April 2026, and the large APIs differ on the details:

| | Key | Reused with a different body | Duplicate while the first is running |
| --- | --- | --- | --- |
| IETF draft 07 | `Idempotency-Key` header | 422 | 409 |
| Stripe | `Idempotency-Key` header, up to 255 characters, kept at least 24 hours | error | conflict; safe to retry |
| Adyen | `idempotency-key` header, up to 64 characters, kept at least 7 days | | |
| PayPal | `PayPal-Request-Id` header | | |
| Checkout.com | `Cko-Idempotency-Key` header | | 409 |
| Square | `idempotency_key` in the body, up to 45 characters | error | |
| GoCardless | `Idempotency-Key` header; a repeat gets 409 naming the existing resource | | |

RecoveryLab's defaults follow from that. It recognizes all of these key names. An audit accepts 400, 409, or 422 for a reused key, because refusing the request matters more than the code. A 409 for a duplicate in flight passes, and a 500 doesn't. Everything is adjustable per scenario when your contract differs. [Idempotency in published APIs](docs/idempotency-in-the-wild.md) has the full comparison with sources.

## Reports and CI

Add any of these to `audit` or `run`:

| Flag | Output |
| --- | --- |
| `--html report.html` | One self-contained page with explanations and full timelines |
| `--junit report.xml` | Your CI's test tab |
| `--markdown summary.md` | A table for a pull request comment or job summary |
| `--badge badge.svg` | A badge for your README |
| `--format json` | The complete result for scripts |

![retry safety: 3/3 held](docs/assets/badge-pass.svg) ![retry safety: 1/6 held](docs/assets/badge-fail.svg)

The repository is also a GitHub Action. Start your API in the job the way you normally do, then:

```yaml
- uses: Wali05/recoverylab@v0.6.0
  with:
    scenario: recoverylab/        # from recoverylab discover, or one .json file
- uses: actions/upload-artifact@v4
  if: always()
  with:
    name: recoverylab-report
    path: recoverylab-report.html
```

Pinned to a release, the action downloads that release's binary and verifies its SHA-256 sum, so it starts in seconds. The job fails on a violation, and the job page gets a summary table with the explanations. Inputs are `command` (`audit` or `run`), `bursts`, `repeat`, `html`, `junit`, `badge`, and `summary`; the `status` output is `PASS`, `VIOLATION`, or `ERROR`.

Anywhere else, run `recoverylab audit --junit report.xml recoverylab/` and use the exit code: `0` every check held, `1` a violation, `2` a check couldn't finish.

## Tested against real projects

Beyond the built-in fixture, I ran RecoveryLab against other people's code. These are local checks of specific setups, not bug reports.

| What | Result | Notes |
| --- | --- | --- |
| Three idempotency libraries: an Express middleware, a FastAPI decorator, a Spring sample | 300 bursts of 16 requests: one effect every time, with 409s where expected. With the guard removed, every burst created 16. | [Contract checks](docs/idempotency-contract-checks.md) |
| [idempot-js](docs/persistent-idempotency-check.md) with SQLite | One order and the same ID across 20 process crashes. | Guard off: a second order in 5 of 5 runs. |
| The same middleware, [key reuse](docs/key-reuse-check.md) | Changed body rejected with 422 in 20 of 20 runs. | |
| [PocketBase](docs/crash-retry-check.md), [NetCore](docs/independent-check.md), [a Spring sample](docs/external-checks.md) | PocketBase and NetCore created two records on retry; the Spring sample created one. | Neither of the first two promises idempotency on those endpoints. |
| 47 small FastAPI, Flask, Express, and Spring apps | 36 created two records on a retried request. | [Part 1](docs/compatibility-checks.md), [part 2](docs/compatibility-checks-2.md). Mostly educational CRUD apps, run with v0.1.2; not a sample of production systems. |

## How it compares

RecoveryLab does one narrow thing: it checks that a single write endpoint stays correct when a request is repeated. Other tools cover the ground around it.

| Tool | What it's for | The difference |
| --- | --- | --- |
| [Toxiproxy](https://github.com/Shopify/toxiproxy) | A proxy that adds latency, timeouts, and dropped connections between services. | It injects faults and leaves the assertions to your tests. RecoveryLab picks the faults that cause retries and judges the outcome. |
| [Schemathesis](https://github.com/schemathesis/schemathesis) | Generates requests from an OpenAPI schema to find crashes and schema violations. | It explores many inputs. RecoveryLab repeats one valid request under failure. They work well together. |
| [Jepsen](https://jepsen.io) | Consistency testing of distributed databases under partitions and clock faults. | It tests the datastore, across a cluster. RecoveryLab tests your handler's retry logic, on a laptop. |
| Load testers such as [k6](https://k6.io) | Throughput and latency under load. | They measure speed. RecoveryLab measures correctness of one operation. |

## Limits

A passing audit means the checks you declared held in these runs. It doesn't prove the endpoint is safe.

- **It sees only the state you expose.** A duplicate charge is invisible if you only count orders. Declare up to 16 [named checks](docs/scenarios.md#observing-state).
- **Local services only.** Requests go to loopback addresses and redirects aren't followed. This is deliberate: the tool creates data and kills processes.
- **Races are a matter of luck.** A race doesn't show up on every run, and a narrow one can slip through five bursts. Raise `--bursts`.
- **State is read immediately.** Writes that land later through a queue need a count that includes pending work.
- **One crash point.** The process is killed after the 2xx. Crashes inside the handler, database failures, and power loss are out of scope.
- **Not checked:** key expiry, key scope between accounts, and whether the request fingerprint covers every field. `discover` reads JSON OpenAPI documents, not YAML.

[Design notes](docs/design.md) describe how each failure is injected and exactly what each verdict means.

## Install

macOS or Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/Wali05/recoverylab/main/install.sh | sh
```

The [script](install.sh) downloads the latest release for your system, verifies it against the published SHA-256 sums, and installs it to `~/.local/bin`. `RECOVERYLAB_VERSION=v0.6.0` picks a version and `RECOVERYLAB_INSTALL_DIR` picks the folder.

With Go 1.23 or newer:

```sh
go install github.com/Wali05/recoverylab/cmd/recoverylab@latest
```

Windows, or by hand: [download a binary](https://github.com/Wali05/recoverylab/releases/latest), rename it to `recoverylab` (`recoverylab.exe` on Windows), make it executable, and put it on your `PATH`. Each release lists SHA-256 checksums. The binaries aren't code-signed.

From source: `go build -o recoverylab ./cmd/recoverylab`.

## Documentation

| | |
| --- | --- |
| [Scenario reference](docs/scenarios.md) | Every setting, with examples, and the built-in fixture's modes |
| [Fixing guide](docs/fixing.md) | The idempotency-key pattern, section by section, with SQL and Go |
| [Idempotency in published APIs](docs/idempotency-in-the-wild.md) | What the IETF draft, Stripe, Adyen, PayPal, and others specify, with sources |
| [Design notes](docs/design.md) | How each failure is injected and what a verdict proves |
| [Changelog](CHANGELOG.md) | What changed in each release |
| [Examples](examples) | One runnable scenario per failure |

## Contributing

Bug reports with a scenario file attached are the most useful contribution. [CONTRIBUTING.md](CONTRIBUTING.md) covers the code layout and how to add a check, and [SECURITY.md](SECURITY.md) how to report a security problem.

```sh
make check    # go vet, go test, go test -race, and the demo
```

RecoveryLab uses only Go's standard library.

## License

[MIT](LICENSE)
