# Scenario reference

A scenario is a JSON file that names one request, the state that shows its effect, and the failure to inject. `recoverylab init` and `recoverylab discover` write these files for you; this page explains every setting so you can edit them or write one by hand.

- [A complete example](#a-complete-example)
- [The five failures](#the-five-failures)
- [The request and its key](#the-request-and-its-key)
- [Observing state](#observing-state)
- [Response checks](#response-checks)
- [Crash after a successful response](#crash-after-a-successful-response)
- [Reading the result](#reading-the-result)
- [Settings at a glance](#settings-at-a-glance)
- [Try it against the built-in fixture](#try-it-against-the-built-in-fixture)

## A complete example

```json
{
  "$schema": "https://raw.githubusercontent.com/Wali05/recoverylab/main/docs/scenario.schema.json",
  "name": "order-is-created-once",
  "scenario": "lost-response",
  "request": {
    "method": "POST",
    "url": "http://127.0.0.1:8080/orders",
    "headers": {
      "Content-Type": "application/json",
      "Idempotency-Key": "recoverylab-{{run_id}}"
    },
    "body": { "sku": "book", "quantity": 1 }
  },
  "observe": {
    "url": "http://127.0.0.1:8080/state",
    "pointer": "/order_count",
    "expected_delta": 1
  },
  "retry_response": {
    "same_json_pointers": ["/order_id"]
  }
}
```

```sh
recoverylab validate scenario.json
recoverylab run scenario.json      # only the failure named in "scenario"
recoverylab audit scenario.json    # every failure that applies
```

The `$schema` line gives editors such as VS Code autocomplete and inline errors. `validate` rejects unknown settings and duplicate JSON keys, including keys nested in the request body, so an overwritten value can't quietly change the experiment.

Use a disposable local service, and keep other writers away from it while a scenario runs. RecoveryLab only talks to loopback addresses (`localhost`, `127.0.0.1`, `::1`) and doesn't follow redirects.

## The five failures

| `scenario` | What RecoveryLab does | What must hold |
| --- | --- | --- |
| `lost-response` | Lets the service process the request, drops the reply, then sends the same request again. | One effect. The retry is 2xx and, if you ask, returns the same IDs. |
| `client-timeout` | Sends the request and closes the connection without reading a reply, then retries. While the retry gets 409 it backs off and tries again, for about three seconds. | One effect. The final retry is 2xx. |
| `concurrent-duplicates` | Sends 2 to 64 copies of the request at the same moment. | One effect. Optionally, only the status codes you allow. |
| `key-reuse` | Sends the request, then a different body with the same idempotency key. | One effect. The changed request is rejected with a 4xx. |
| `crash-after-ack` | Starts your service, sends the request, kills the process after the 2xx, restarts it, and optionally retries. | The acknowledged effect survived, and the retry didn't repeat it. |

`run` performs the one named in the file. `audit` ignores that field and runs all five in this order: lost response, client timeout, concurrent duplicates (five bursts by default, `--bursts` changes it), key reuse, crash after ack. A step that can't apply is skipped with the reason, such as a crash check without a `service` block.

`client-timeout` hangs up as soon as the request is on the wire, while your handler is still working. To hang up later, set `"hang_up_after": "200ms"` (up to `10s`). If the handler has already replied by then, the run behaves like a lost response.

A single burst may miss an intermittent race. `recoverylab run --repeat 20 scenario.json` tries 20 independent runs, each with a fresh `{{run_id}}`, and fails if any of them does.

## The request and its key

`request` takes a `method` (`POST`, `PUT`, `PATCH`, or `DELETE`), a `url`, optional `headers`, and an optional JSON `body` of up to 1 MiB.

`{{run_id}}` is replaced once per run, so the original request and its retry share a value while the next run gets a new one. Put it wherever your service identifies an operation: the idempotency key, the URL, or a field in the body. Use it in unique fields such as an email address too, so the second run doesn't collide with the first.

RecoveryLab recognizes the idempotency key by name, because [published APIs don't agree on one](idempotency-in-the-wild.md):

- any header whose name contains `idempotency`, such as `Idempotency-Key`, `X-Idempotency-Key`, or `Cko-Idempotency-Key`
- `PayPal-Request-Id`
- a top-level body field whose name contains `idempotency`, such as `idempotency_key`

`init` and `discover` add `Idempotency-Key` by default. Pass `--key-header X-Idempotency-Key` for another name, or `--no-key` if your API identifies operations some other way.

For secrets, write `"Authorization": "Bearer {{env:API_TOKEN}}"`. `{{env:NAME}}` reads the variable when the scenario runs, works only in header values, and stops the run with the variable's name if it isn't set. Reports never include headers.

## Observing state

RecoveryLab reads your state before and after the experiment and checks `observed = baseline + expected_delta`.

```json
"observe": { "url": "http://127.0.0.1:8080/state", "pointer": "/order_count", "expected_delta": 1 }
```

- `pointer` is an [RFC 6901 JSON Pointer](https://www.rfc-editor.org/rfc/rfc6901) to an integer. `""` means the whole response.
- `"measure": "length"` counts the items in an array instead, so a plain list endpoint works: `{ "url": ".../orders", "pointer": "/data", "measure": "length", "expected_delta": 1 }`. A `null` list counts as zero. A paginated list only shows one page, so use a page size larger than the test data.
- `expected_delta` is what one successful request should change: `1` for a create, `-1` for a delete.
- `headers` are sent with the `GET`, for state endpoints that need auth.

One count can hide another broken effect. To watch several, replace `observe` with up to 16 named `checks`:

```json
"checks": [
  { "name": "orders",  "url": "http://127.0.0.1:8080/state", "pointer": "/order_count",  "expected_delta": 1 },
  { "name": "charges", "url": "http://127.0.0.1:8080/state", "pointer": "/charge_count", "expected_delta": 1 }
]
```

Make sure the endpoint measures the thing you care about. An order count can reveal duplicate orders; an HTTP 200 alone can't. Writes that land later (queues, eventual consistency) need a count that includes pending work, because RecoveryLab reads state as soon as the requests finish.

## Response checks

State decides most verdicts. These settings add checks on the replies.

**`retry_response`** applies to `lost-response`, `client-timeout`, and `crash-after-ack`. A retry must be 2xx unless you say otherwise.

| Setting | Meaning |
| --- | --- |
| `same_json_pointers` | Values that must match between the original reply and the retry, such as `["/order_id"]`. A different 2xx is fine (201, then 200) as long as these match. |
| `compare_ids` | Find ID fields (`id`, `uuid`, names ending in `_id` or `Id`) in the original reply, top level or one object down, and require the same values on retry. Per-request fields such as `request_id` and `trace_id` are skipped. `audit` turns this on. |
| `allowed_statuses` | The exact codes a retry may return, for APIs that answer duplicates with something other than 2xx: `[409]`. |

`client-timeout` never reads the first reply, so it only uses `allowed_statuses`.

**`concurrent_response`** applies to `concurrent-duplicates`.

| Setting | Meaning |
| --- | --- |
| `allowed_statuses` | The codes a burst may return, such as `[201, 409]` for one winner and conflicts for the rest. Anything else is a violation even if the count is right. |
| `no_server_errors` | Any 5xx in the burst is a violation. `audit` turns this on. |

Without this block, a burst's status codes are recorded but only state decides the verdict.

**Key reuse** needs `changed_body`, a JSON body that differs from `request.body` by value (not just formatting or key order). `audit` makes one for you by changing the first number, string, or boolean it finds, and says what it changed.

| Setting | Meaning |
| --- | --- |
| `expected_reuse_status` | The one 4xx code that rejects a reused key. `run` defaults to 422, the IETF draft's choice. |
| `reuse_response.allowed_statuses` | Several acceptable 4xx codes. `audit` uses `[400, 409, 422]` unless you set either. |

Response bodies used for comparison are limited to 1 MiB and are never written to reports.

## Crash after a successful response

This check needs a foreground process RecoveryLab can start and kill:

```json
"scenario": "crash-after-ack",
"service": {
  "command": ["/absolute/path/to/my-service", "--port", "8080"],
  "ready_url": "http://127.0.0.1:8080/health",
  "startup_timeout": "10s"
}
```

RecoveryLab waits for `ready_url`, reads the baseline, sends the request, kills the process after the 2xx, restarts it, and reads state again. With `retry_response` present (an audit always adds it), it reads state **before** resending the request, then compares the replies and reads state once more. The first read matters: otherwise a retry that recreates a lost write would make the final count look right.

- The command must be the server itself, not a shell wrapper, so the process killed is the one serving requests. It must keep its data outside the process.
- Relative command paths resolve against `service.working_dir`, which defaults to the scenario file's folder.
- `ready_url` must not answer 2xx before RecoveryLab starts the process. That guards against testing a leftover server on the same port.
- **Scenario files are code.** The command runs on your machine with your permissions. Only run scenarios you trust.
- For Docker Compose, [publish the port on loopback](https://docs.docker.com/get-started/docker-concepts/running-containers/publishing-ports/), for example `ports: ["127.0.0.1:8080:8080"]`. The crash check can't kill a container; the other four work against one.

This is a process crash after acknowledgement. It doesn't crash a separate database, simulate power loss, or pick a crash point inside your handler.

## Reading the result

| Exit code | Result | Meaning |
| --- | --- | --- |
| `0` | `PASS` | Every state and response check held. |
| `1` | `VIOLATION` | The failure was injected and a check failed. |
| `2` | `ERROR` | Setup, a request, or an observation failed, so there's no verdict either way. |

These are the built binary's exit codes; `go run` can wrap a nonzero exit.

| Flag | Output |
| --- | --- |
| `--format json` | The full result on stdout: every attempt's status and a timestamped event timeline. `--output FILE` saves it. |
| `--html FILE` | A single self-contained page with the explanations and timelines. |
| `--junit FILE` | JUnit XML for a CI test tab. |
| `--markdown FILE` | A summary table, appended, so it suits `$GITHUB_STEP_SUMMARY`. |
| `--badge FILE` | An SVG badge such as "retry safety: 4/4 held". |

Color turns off when output is piped or `NO_COLOR` is set.

In JSON, a crash run with a retry has both `after_restart_checks` (before the retry) and `checks` (after it). A mismatch in either is a violation. If the original reply lacks a value you asked to compare, the result is `ERROR`; if the retry lacks or changes it, `VIOLATION`.

## Settings at a glance

| Setting | Applies to | Default |
| --- | --- | --- |
| `name` | all | the file name |
| `scenario` | `run` | required for `run` |
| `timeout` | all | `20s` for the whole experiment |
| `request` | all | required |
| `observe` or `checks` | all | one is required |
| `hang_up_after` | `client-timeout` | `0s` |
| `concurrency` | `concurrent-duplicates` | `16` (2 to 64) |
| `changed_body` | `key-reuse` | generated by `audit` |
| `expected_reuse_status`, `reuse_response` | `key-reuse` | 422 for `run`; 400, 409, or 422 for `audit` |
| `retry_response` | `lost-response`, `client-timeout`, `crash-after-ack` | retry must be 2xx |
| `concurrent_response` | `concurrent-duplicates` | none for `run`; `no_server_errors` for `audit` |
| `service` | required by `crash-after-ack` | none |

The [JSON Schema](scenario.schema.json) is the exact definition, and [design notes](design.md) explain how each failure is injected and what a verdict does and doesn't prove.

## Try it against the built-in fixture

The binary includes a small service with a correct mode and several deliberately broken ones. Start it in one terminal:

```sh
recoverylab fixture --mode correct --listen 127.0.0.1:8080 --journal .recoverylab/fixture.jsonl
```

and run the [examples](../examples) in another:

```sh
recoverylab run examples/lost-response.json
recoverylab run examples/client-timeout.json
recoverylab run examples/concurrent-duplicates.json
recoverylab run examples/key-reuse.json
recoverylab run examples/crash-retry.json   # starts its own fixture
```

Stop the fixture before changing its mode, and give each mode a **new journal path**.

| Mode | The bug | Caught by |
| --- | --- | --- |
| `correct` | none | |
| `duplicate-bug` | Ignores the key and writes every time. | `lost-response`, `client-timeout`, `key-reuse` |
| `race-bug` | Checks for the key, pauses, then writes. | `concurrent-duplicates` |
| `abort-bug` | Saves the effect, then drops the key when the client disconnects. | `client-timeout`; it passes `lost-response` and `concurrent-duplicates` |
| `early-ack-bug` | Answers 201 before the write is durable. | `crash-after-ack` |
| `replay-bug` | Deduplicates, but returns a different ID on retry. | `lost-response` with `retry_response` |
| `repair-after-crash-bug` | Loses the write in a crash and recreates it on retry. | `crash-after-ack` with `retry_response` |

Only `correct` compares the body with the one first sent under the key, so `key-reuse` fails in every other mode.
