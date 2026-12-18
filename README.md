# go-payments-service

[![CI](https://github.com/rohitgmehta029-cyber/go-payments-service/actions/workflows/ci.yml/badge.svg)](https://github.com/rohitgmehta029-cyber/go-payments-service/actions/workflows/ci.yml)

A small payments service in Go that focuses on the parts that usually go wrong in production: **duplicate requests, duplicate or out-of-order webhooks, and lost events**. Standard library only: about 1,000 lines of code plus tests, readable in ten minutes.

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

## Design

```
 client ──POST /v1/payment_intents──▶ ┌──────────────┐
        (Idempotency-Key)             │   HTTP API   │
                                      │              │   one transaction:
 provider ──POST /webhooks/provider─▶ │  verify sig  │──▶ intent + event-seen + outbox row
           (X-Signature)              └──────────────┘
                                                              │
                                      ┌──────────────┐        ▼
 merchant ◀──signed POST, retries──── │ outbox worker│◀── claim due rows (lease)
                                      └──────────────┘
```

**Payment intent lifecycle**

```
requires_confirmation ──confirm──▶ processing ──charge.succeeded──▶ succeeded
          │                             └──────charge.failed──────▶ failed
          └──cancel──▶ canceled
```

Amounts are `int64` minor units (paise, cents), never floats.

## Run it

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

Configuration (environment variables):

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
