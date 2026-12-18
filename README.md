# go-payments-service

[![CI](https://github.com/rohitgmehta029-cyber/go-payments-service/actions/workflows/ci.yml/badge.svg)](https://github.com/rohitgmehta029-cyber/go-payments-service/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.23-00ADD8?logo=go&logoColor=white)
![Dependencies](https://img.shields.io/badge/dependencies-stdlib%20only-success)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Live demo](https://img.shields.io/badge/live%20demo-Render-46E3B7?logo=render&logoColor=white)](https://go-payments-service.onrender.com)

**A small, production-minded payments service in Go.** It handles the parts that usually break in real payment systems: duplicate requests, duplicate or out-of-order webhooks, and events lost when a partner is down.

**Live demo:** [go-payments-service.onrender.com](https://go-payments-service.onrender.com) (free instance: the first request after a quiet spell can take about 50 seconds)

![Demo: idempotent create, replay, signed webhook delivered twice, final state](docs/demo.gif)

<sub>Real output from a local run. [MP4 version](docs/demo.mp4).</sub>

## Features

- **Idempotency keys** on every write: retries replay the stored response, a reused key with a different body is rejected with `422`.
- **Signed webhooks**: HMAC-SHA256 with a timestamp, constant-time compare, replay window and secret rotation.
- **Exactly-once effects**: each provider event ID is recorded in the same transaction as the state change, so duplicates are acknowledged and ignored.
- **Explicit state machine**: out-of-order events get a `409` and are retried by the provider; a finished payment never moves backwards.
- **Transactional outbox**: merchant notifications survive crashes and downtime, with exponential backoff, jitter and a dead-letter state.
- **Standard library only**: about 1,000 lines plus tests, readable in ten minutes. CI runs lint, race-detector tests and a Docker build.

## The problem

Payment systems talk over unreliable networks. A client times out and retries, so the same payment can be created twice. A provider delivers the same webhook three times, or delivers "succeeded" before your own "confirm" has committed. A merchant's endpoint is down when you try to tell them a payment succeeded. Each of these turns into double charges, stuck payments or angry support tickets.

This service shows one clean way to handle each of them.

| Failure | How it's handled | Where |
|---|---|---|
| Client retries a POST | `Idempotency-Key` header: same key + same body replays the stored response; same key + different body → `422`; retry while the first is still running → `409` | `internal/idempotency` |
| Forged or replayed webhook | HMAC-SHA256 over `timestamp.body`, constant-time compare, 5-minute tolerance, multiple `v1` signatures for secret rotation | `internal/signature` |
| Provider sends the same event twice | Event ID stored **in the same transaction** as the state change; duplicates are acknowledged with no side effects | `internal/httpapi` |
| Events arrive out of order | Explicit state machine; illegal transitions return `409` so the provider retries later, and a finished payment can never move backwards | `internal/payment` |
| Merchant endpoint is down | Transactional outbox + worker with exponential backoff, jitter and a dead-letter state | `internal/outbox`, `internal/store` |

## Architecture

```mermaid
flowchart LR
    C[Client] -- "POST /v1/payment_intents<br/>Idempotency-Key" --> API
    P[Payment provider] -- "POST /webhooks/provider<br/>X-Signature (HMAC)" --> API
    subgraph Service
      API[HTTP API<br/>idempotency + signature check] -- "one transaction:<br/>intent + event seen + outbox row" --> DB[(Store)]
      W[Outbox worker<br/>backoff + jitter + dead letter] -- claim due rows --> DB
    end
    W -- "signed POST, retried" --> M[Merchant webhook]
```

### Payment intent lifecycle

```mermaid
stateDiagram-v2
    [*] --> requires_confirmation
    requires_confirmation --> processing: confirm
    requires_confirmation --> canceled: cancel
    processing --> succeeded: charge.succeeded
    processing --> failed: charge.failed
    succeeded --> [*]
    failed --> [*]
    canceled --> [*]
```

Amounts are `int64` minor units (paise, cents), never floats.

## Quick start

```bash
make run                 # API on :8080, events are logged to stdout
make test                # unit + end-to-end HTTP tests with the race detector
make docker              # distroless image
```

It also deploys as-is to Render's free plan (`render.yaml`, Dockerfile build, listens on `$PORT`). The demo instance keeps data in memory, so it resets when the free instance sleeps.

Try the full flow:

```bash
# create (run it twice: the second call replays the first response)
curl -s -X POST localhost:8080/v1/payment_intents \
  -H 'Idempotency-Key: order-42' \
  -d '{"amount":49900,"currency":"INR","customer_ref":"cust_1"}'

# confirm
curl -s -X POST localhost:8080/v1/payment_intents/<id>/confirm -H 'Idempotency-Key: confirm-42'

# pretend to be the provider (send it twice to see duplicate handling)
go run ./cmd/devprovider -intent <id> -outcome succeeded -event-id evt_demo_1

curl -s localhost:8080/v1/payment_intents/<id>
```

## Configuration

All settings are environment variables:

| Variable | Default | Purpose |
|---|---|---|
| `ADDR` | `:8080` | listen address |
| `PROVIDER_WEBHOOK_SECRET` | dev secret | verifies incoming provider webhooks |
| `MERCHANT_WEBHOOK_URL` | unset (log only) | where outbox events are delivered |
| `MERCHANT_WEBHOOK_SECRET` | dev secret | signs outgoing events |

## API

| Method | Path | Notes |
|---|---|---|
| `POST` | `/v1/payment_intents` | `{amount, currency, customer_ref}`; needs `Idempotency-Key` |
| `GET` | `/v1/payment_intents/{id}` | |
| `POST` | `/v1/payment_intents/{id}/confirm` | needs `Idempotency-Key` |
| `POST` | `/v1/payment_intents/{id}/cancel` | only before confirm |
| `POST` | `/webhooks/provider` | `charge.succeeded` / `charge.failed`, signed |
| `GET` | `/healthz` | |

Outgoing events: `payment_intent.created`, `.processing`, `.succeeded`, `.failed`, `.canceled`, each with `X-Event-Id` (for the merchant's own dedupe) and `X-Signature`.

## Design decisions

- **Outbox instead of sending inline.** Calling the merchant inside the request would couple our latency and availability to theirs, and a crash between "commit" and "send" would lose the event. Writing the event in the same transaction as the state change makes delivery at-least-once.
- **Dedupe on event ID, inside the transaction.** Checking "have I seen this event?" in a separate step leaves a window where two concurrent deliveries both pass the check.
- **Return non-2xx when we can't apply an event yet.** A `409` for an out-of-order webhook lets the provider's own retry schedule sort it out instead of us parking events.
- **Don't cache 5xx responses for idempotency keys.** A server error means nothing was committed, so the client should be able to retry with the same key.
- **Equal-jitter backoff.** Half fixed, half random: retries spread out, but never fire immediately.
- **In-memory store behind a transaction API.** Keeps the repo runnable with zero setup. `store.Memory.Tx` behaves like `BEGIN … COMMIT`, so a Postgres version is a drop-in.

## What I'd add for production

- Postgres store: unique index on `(event_id)`, outbox claimed with `SELECT … FOR UPDATE SKIP LOCKED` so several workers can run.
- Idempotency keys persisted and scoped per API client, not just per path.
- Authentication on the API, rate limits, and metrics (outbox lag, dead-letter count, webhook rejection rate).
- A reconciliation job that polls the provider for intents stuck in `processing`.

## Layout

```
cmd/server          HTTP server + outbox worker, graceful shutdown
cmd/devprovider     sends signed test webhooks
internal/payment    intent model and state machine
internal/signature  HMAC signing and verification
internal/idempotency Idempotency-Key middleware
internal/outbox     message model, backoff, worker, HTTP sender
internal/store      in-memory transactional store
internal/httpapi    handlers and end-to-end tests
```

## License

MIT
