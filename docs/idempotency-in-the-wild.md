# Idempotency in published APIs

RecoveryLab's checks and defaults come from what a draft standard and several large APIs say they do. This page collects those rules in one place, with links, and shows which check exercises each one. It was last reviewed in November 2026. Vendors change their documentation, so follow the links before relying on a detail.

- [The draft standard](#the-draft-standard)
- [What published APIs do](#what-published-apis-do)
- [What they agree on](#what-they-agree-on)
- [Where they differ, and what RecoveryLab does about it](#where-they-differ-and-what-recoverylab-does-about-it)
- [When the client hangs up](#when-the-client-hangs-up)
- [What RecoveryLab can't check](#what-recoverylab-cant-check)
- [Sources](#sources)

## The draft standard

[The Idempotency-Key HTTP Header Field](https://datatracker.ietf.org/doc/draft-ietf-httpapi-idempotency-key-header/) is an Internet-Draft from the IETF's HTTP APIs working group. Revision 07 is dated October 2025 and expired in April 2026 without becoming an RFC, so treat it as a well-known description of common practice, not as a standard. Its error handling section says a server SHOULD answer:

| Situation | Status | RecoveryLab check |
| --- | --- | --- |
| The key is required and missing | 400 | Not checked; many APIs make the key optional. |
| The key is reused with a different request payload | 422 | `key-reuse` |
| A retry arrives while the first request is still being processed | 409 | `concurrent-duplicates`, `client-timeout` |

A retry of a request that already finished gets the first result again. The draft leaves the fingerprint (what counts as "the same request") and how long keys are kept to each API.

## What published APIs do

| API | Where the key goes | Limits and lifetime | Repeat of a finished request | Notable rules |
| --- | --- | --- | --- | --- |
| [Stripe](https://docs.stripe.com/api/idempotent_requests) | `Idempotency-Key` header | Up to 255 characters. Keys can be removed once they are at least 24 hours old. | Replays the saved status code and body of the first request, "regardless of whether it succeeds or fails", 500s included. | Compares the parameters with the original request and errors if they differ. Results aren't saved when validation fails or when the request conflicts with one running concurrently, so those can be retried. `POST` only. Its [error handling guide](https://docs.stripe.com/error-low-level) describes an `Idempotent-Replayed: true` response header on replays. |
| [Adyen](https://docs.adyen.com/development-resources/api-idempotency) | `idempotency-key` header | Up to 64 characters. Valid for at least 7 days. | Returns the first response. | Keys are scoped to the company account, and are not shared between regional endpoints. |
| [PayPal](https://developer.paypal.com/api/rest/reference/idempotency/) | `PayPal-Request-Id` header | Varies by API. | Returns the latest status of the earlier request. | Not every PayPal API supports it. |
| [Checkout.com](https://www.checkout.com/docs/developer-resources/api/idempotency) | `Cko-Idempotency-Key` header | See their page. | Returns the first response. | Concurrent requests with one key: one is processed, the others get 409. They suggest waiting before trying again. |
| [GoCardless](https://docs.gocardless.com/docs/api-reference/responses-and-errors) | `Idempotency-Key` header | See their page. | **409** with the error `idempotent_creation_conflict`, which points at the resource that already exists. | A repeat is not a 2xx here. Declare it with `"retry_response": { "allowed_statuses": [409] }`. |
| [Square](https://developer.squareup.com/docs/build-basics/common-api-patterns/idempotency) | `idempotency_key` field in the request body | Up to 45 characters. | Returns the first response. | Reusing a key with different request data is an error. |
| UK Open Banking payment initiation, as implemented by banks such as [Santander](https://developer.santander.co.uk/sanuk/external/node/4028) | `x-idempotency-key` header | Up to 40 characters. Valid for 24 hours. | Returns the first response. | |
| [AWS](https://aws.amazon.com/builders-library/making-retries-safe-with-idempotent-apis/) (for example EC2 `RunInstances`) | `ClientToken` request parameter | Varies by service. | A response equivalent to the original. | The Builders' Library article explains why recording the token and doing the work must succeed or fail together. |

Limits and lifetimes I couldn't confirm are left as "see their page" instead of guessed. The PayPal and Open Banking rows rest partly on secondary sources and bank implementations, so check them against the current documentation before you depend on them.

## What they agree on

1. **The client chooses the key**, one per operation, and reuses it only to retry that operation. UUIDs are the usual advice.
2. **A retry must not repeat the effect.** This is the whole point, and it is what every RecoveryLab check counts.
3. **A retry learns the outcome of the first request.** Most replay the first response. GoCardless answers 409 and names the existing resource, which gives the client the same information another way.
4. **Keys expire.** Twenty-four hours is the shortest window above. A retry after that is a new request.

## Where they differ, and what RecoveryLab does about it

| Difference | RecoveryLab's behavior |
| --- | --- |
| **The key's name.** Five names in the table above, and Square's isn't a header. | Any header whose name contains `idempotency`, plus `PayPal-Request-Id`, counts as the key. So does a top-level body field such as `idempotency_key`. `init` and `discover` take `--key-header NAME`, and `discover` uses the name your OpenAPI document declares. |
| **The code for a reused key.** 422 in the draft; other APIs use other 4xx codes. | `audit` accepts 400, 409, or 422, as long as nothing extra is written. `"expected_reuse_status": 422` pins one code, and `"reuse_response": { "allowed_statuses": [...] }` lists several. A 2xx is always a violation: the client would think its changed request went through. |
| **The answer to a finished duplicate.** A replayed 2xx for most, 409 for GoCardless. | A retry must be 2xx by default. `"retry_response": { "allowed_statuses": [409] }` declares the other contract. |
| **A duplicate while the first request runs.** 409 in the draft and at Stripe and Checkout.com; some services make it wait instead. | Both pass. A burst may return any mix of codes without a 5xx, and `client-timeout` backs off on 409 and tries again. A 500 is a violation in an audit: clients retry 500s, which feeds the race. |
| **Whether errors are replayed.** Stripe replays a saved 500; others may run the request again. | Not judged. RecoveryLab only retries requests that succeeded. |

## When the client hangs up

A lost reply is not the only way a client ends up retrying. Often the client stops waiting while the server is still working, and what the server does next depends on the framework:

- **Go** cancels the request's context when the client's connection closes ([`net/http` documentation](https://pkg.go.dev/net/http#Request.Context)), so a database call made with that context fails mid-handler.
- **ASP.NET Core** signals `HttpContext.RequestAborted`, which cancels any call given that token. Behind IIS the signal may not arrive ([Gérald Barré's write-up](https://www.meziantou.net/handling-aborted-requests-in-asp-net-core.htm)).
- **FastAPI and Starlette** only watch for a disconnect during streaming responses by default, so an ordinary handler runs to completion ([Marcelo Trylesinski's explanation](https://marcelotryle.pages.dev/blog/2024/06/06/understanding-client-disconnection-in-fastapi/)).

A handler that is cancelled between saving the effect and saving the key, or the other way round, leaves the retry with the wrong answer. The `client-timeout` check reproduces this: it sends the request, closes the connection without reading a reply, and retries. [The fixing guide](fixing.md#survive-a-client-that-hangs-up) covers the three ways it goes wrong.

## What RecoveryLab can't check

- **Key expiry.** Waiting 24 hours isn't practical in a local test.
- **Scope.** Whether two accounts can collide on the same key needs two sets of credentials and knowledge of your tenancy model.
- **Fingerprint coverage.** `key-reuse` changes one value in the body. It doesn't prove the fingerprint covers every field that matters.
- **Database failures, power loss, and crashes inside the handler.** `crash-after-ack` kills the process after a 2xx. Earlier crash points need failpoints in your service.

## Sources

- IETF HTTPAPI working group, [The Idempotency-Key HTTP Header Field](https://datatracker.ietf.org/doc/draft-ietf-httpapi-idempotency-key-header/), draft 07
- Stripe, [Idempotent requests](https://docs.stripe.com/api/idempotent_requests) and [Advanced error handling](https://docs.stripe.com/error-low-level)
- Stripe engineering blog, [Designing robust and predictable APIs with idempotency](https://stripe.com/blog/idempotency)
- Adyen, [API idempotency](https://docs.adyen.com/development-resources/api-idempotency)
- PayPal, [Idempotency](https://developer.paypal.com/api/rest/reference/idempotency/)
- Checkout.com, [Idempotency](https://www.checkout.com/docs/developer-resources/api/idempotency)
- GoCardless, [Responses and errors](https://docs.gocardless.com/docs/api-reference/responses-and-errors)
- Square, [Idempotency](https://developer.squareup.com/docs/build-basics/common-api-patterns/idempotency)
- AWS Builders' Library, [Making retries safe with idempotent APIs](https://aws.amazon.com/builders-library/making-retries-safe-with-idempotent-apis/)
- Brandur Leach, [Implementing Stripe-like Idempotency Keys in Postgres](https://brandur.org/idempotency-keys)
