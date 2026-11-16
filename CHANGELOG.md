# Changelog

## 0.7.0

A new failure, and defaults that match how published APIs behave.

- New check: **client timeout**. RecoveryLab sends the request, hangs up without reading the reply, and retries, backing off while the service answers 409. It catches a handler that is cancelled halfway when the client disconnects: the effect saved without its key, the key saved without its effect, or a key left locked. `audit` runs it automatically; `"scenario": "client-timeout"` runs it alone, and `hang_up_after` delays the disconnect.
- Idempotency keys are recognized under the names real APIs use: any header containing `idempotency` (`X-Idempotency-Key`, `Cko-Idempotency-Key`), `PayPal-Request-Id`, and a body field such as `idempotency_key`. `init` and `discover` take `--key-header`, and `discover` uses the name the OpenAPI document declares.
- An audit accepts 400, 409, or 422 as the rejection of a reused key, since published APIs don't agree on one code. `expected_reuse_status` still pins a single code, and the new `reuse_response.allowed_statuses` lists several.
- The demo covers all five failures in one table.
- The fixture has an `abort-bug` mode that only the client-timeout check catches, and its correct mode marks replays with `Idempotent-Replayed: true`.
- New docs: [Idempotency in published APIs](https://github.com/Wali05/recoverylab/blob/main/docs/idempotency-in-the-wild.md), a sourced comparison of the IETF draft, Stripe, Adyen, PayPal, Checkout.com, GoCardless, and Square, and a [scenario reference](https://github.com/Wali05/recoverylab/blob/main/docs/scenarios.md). The fixing guide has a section on clients that hang up.
- The README is reorganized, with a comparison to related tools and a list of limits.
- Release binaries come with a build provenance attestation.
- `recoverylab help` is shorter and lists every command, failure, and report format.

Scenario files from 0.6 still load and run the same way. In JSON reports, `key_reuse_response.expected_http_status` is replaced by `allowed_http_statuses` when several codes are accepted, as in an audit.

## 0.6.0

Stricter checks, a guide to fixing what they find, and faster installs.

- A retry must now return the same IDs as the lost reply. `audit` compares fields such as `id` and `order_id` automatically, and `retry_response.compare_ids` turns it on for `run`. Per-request fields like `request_id` are ignored.
- A concurrent burst fails on any 5xx in an audit, even when the count is right. A duplicate in flight should get 409. `concurrent_response.no_server_errors` turns this on for `run`.
- [The fixing guide](https://github.com/Wali05/recoverylab/blob/main/docs/fixing.md) explains the idempotency-key pattern with PostgreSQL and Go code, and every finding links to the section that fixes it.
- `{{env:NAME}}` in header values reads secrets from the environment, so tokens stay out of scenario files.
- `install.sh` installs the latest release on macOS and Linux after checking its SHA-256 sum.
- The GitHub Action downloads and verifies the release binary when pinned to a release instead of building from source.
- Release notes start with the version's changelog section.
- CI runs `staticcheck` and installs the published release with `install.sh`. Added issue forms, Dependabot, and security and contributing notes.

## 0.5.0

The big change: you no longer have to write scenarios by hand or read raw numbers to understand a failure.

- `audit` runs every failure that applies to a request (lost response, concurrent bursts, key reuse, and crash after ack) and prints a report card. It takes one file, several, or a folder.
- `discover` reads an OpenAPI 3 or Swagger 2 JSON document from your running service or a file and writes a scenario for every `POST` it can count, with bodies built from the schema.
- `init` looks at a state endpoint, finds the counters and lists in it, and writes a scenario for one endpoint.
- Every `VIOLATION` and `ERROR` explains what happened, the likely cause, and what usually fixes it.
- `"measure": "length"` counts the items in a list, so a plain `GET /orders` works as a state check.
- New report formats: `--html` (single file, light and dark), `--junit` for CI test tabs, `--markdown` for job summaries and PR comments, and `--badge` for a README badge.
- The repository is a GitHub Action.
- A JSON Schema for scenario files gives editors autocomplete and inline errors.
- Terminal output uses color when it's a terminal, and respects `NO_COLOR`.
- The fixture now serves `GET /operations` and `/openapi.json`.

Scenario files from 0.4 still load and run the same way.

## 0.4.2

- `key-reuse` checks that a changed body with a reused key is rejected and writes nothing.

## 0.4.1

- Stricter scenario parsing. Tested crash retries against a SQLite-backed idempotency middleware.

## 0.4.0

- `crash-after-ack` can retry the same request after restart and checks state before and after that retry.

## 0.3.0

- `concurrent_response.allowed_statuses` checks the HTTP codes returned by a burst.

## 0.2.0

- `retry_response` checks the retry's status and compares selected JSON values with the original reply.
- Tried against PocketBase, a Spring sample, and 47 more small APIs.

## 0.1.2

- Fixed the version shown after `go install`.

## 0.1.1

- Simpler demo output.

## 0.1.0

- First release: `lost-response`, `concurrent-duplicates`, and `crash-after-ack`, repeat runs, and multiple state checks.
