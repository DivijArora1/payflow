# PayFlow

> A standalone, idempotent payment service in Go. Any application can call it to collect money, and it handles gateway communication, payment state, refunds and webhooks safely.

![Go](https://img.shields.io/badge/Go-1.22+-00ADD8?logo=go&logoColor=white)
![PostgreSQL](https://img.shields.io/badge/PostgreSQL-16-4169E1?logo=postgresql&logoColor=white)
![Docker](https://img.shields.io/badge/Docker-ready-2496ED?logo=docker&logoColor=white)
![CI](https://github.com/<your-username>/payflow/actions/workflows/ci.yml/badge.svg)

<!--
HOW TO USE THIS TEMPLATE
1. Replace every <placeholder> and every "TBD" with real values.
2. Tick a checkbox [x] only when the feature is actually built and tested.
3. Delete anything you did not build. Never claim features or numbers you don't have.
4. Delete this comment block before publishing.
-->

---

## Table of Contents

- [Overview](#overview)
- [Features](#features)
- [Architecture](#architecture)
- [Payment State Machine](#payment-state-machine)
- [Tech Stack](#tech-stack)
- [Project Structure](#project-structure)
- [Getting Started](#getting-started)
- [Configuration](#configuration)
- [API Reference](#api-reference)
- [Design Decisions](#design-decisions)
- [Testing](#testing)
- [Monitoring](#monitoring)
- [Load Test Results](#load-test-results)
- [Demo: Booking App](#demo-booking-app)
- [Roadmap](#roadmap)
- [Author](#author)

---

## Overview

Companies rarely let every product team integrate directly with a payment gateway. Instead, one internal **payment service** handles money movement for all of them. PayFlow is a small version of that service.

It does **not** process cards or move real money. It sits between your applications and a payment gateway (Razorpay or Stripe in **test mode**) and solves the hard backend problems:

- Retried requests must never charge a customer twice.
- Payment status must move through valid states only.
- Gateway webhooks arrive late, out of order, or twice, and must be handled safely.
- Every status change must be auditable.

The service is generic. It knows only an amount, a currency, a `reference_id` from the calling app (such as an `order_id` or `booking_id`) and a status. What the payment is *for* is the caller's concern, so it can be plugged into any project.

---

## Features

**Core**
- [ ] Create and fetch payments (`POST /payments`, `GET /payments/{id}`)
- [ ] **Idempotency keys** so retries never create duplicate charges
- [ ] **Payment state machine** that rejects illegal transitions
- [ ] **Webhook receiver** with HMAC signature verification and duplicate-event handling
- [ ] **Refunds** (full and partial) with over-refund protection
- [ ] **Append-only ledger** (`payment_events`) recording every state change
- [ ] Pluggable gateway interface (mock gateway for tests, Razorpay/Stripe test mode for real flows)
- [ ] Callback notifications to the calling app, with retry and exponential backoff

**Engineering**
- [ ] Unit and integration tests
- [ ] Dockerfile and docker-compose (one-command setup)
- [ ] GitHub Actions CI (vet, test, build)
- [ ] Postman collection

**Extras (optional)**
- [ ] Redis for idempotency-key storage (TTL) and rate limiting
- [ ] Prometheus metrics and a Grafana dashboard
- [ ] Load test with documented results

---

## Architecture

```mermaid
flowchart LR
    A[Client App<br/>e.g. Booking Demo] -->|POST /payments<br/>Idempotency-Key| B[PayFlow API]
    B --> C[(PostgreSQL)]
    B -->|CreateOrder / Refund| D[Gateway Interface]
    D --> E[Mock Gateway]
    D --> F[Razorpay / Stripe<br/>test mode]
    F -->|Webhook| B
    B -->|Status callback<br/>with retries| A
```

**Typical flow**

1. The client app calls `POST /payments` with an amount, a `reference_id` and an `Idempotency-Key` header.
2. PayFlow stores the payment as `CREATED`, creates an order with the gateway, and moves it to `PENDING`.
3. The customer pays using the gateway's test checkout.
4. The gateway sends a webhook. PayFlow verifies the signature, ignores duplicates, and updates the status to `SUCCESS` or `FAILED` inside a database transaction, writing a ledger row.
5. PayFlow notifies the client app via its callback URL.
6. If the order is cancelled, the client calls `POST /refunds`.

---

## Payment State Machine

```mermaid
stateDiagram-v2
    [*] --> CREATED
    CREATED --> PENDING: gateway order created
    CREATED --> FAILED: gateway error
    PENDING --> SUCCESS: webhook: payment captured
    PENDING --> FAILED: webhook: payment failed
    SUCCESS --> PARTIALLY_REFUNDED: partial refund
    SUCCESS --> REFUNDED: full refund
    PARTIALLY_REFUNDED --> REFUNDED: remaining amount refunded
    FAILED --> [*]
    REFUNDED --> [*]
```

Any transition not shown above is rejected with `409 Conflict`.

---

## Tech Stack

| Layer | Choice |
|---|---|
| Language | Go |
| HTTP router | chi (or Gin) |
| Database | PostgreSQL |
| Gateway | Razorpay / Stripe (test mode) + in-memory mock |
| Containers | Docker, docker-compose |
| CI | GitHub Actions |
| Cache / rate limit | Redis *(optional)* |
| Observability | Prometheus, Grafana *(optional)* |
| Load testing | k6 or hey |

---

## Project Structure

```
payflow/
├── cmd/
│   ├── payment-service/     # PayFlow entrypoint
│   └── booking-demo/        # mock booking app that uses PayFlow
├── internal/
│   ├── payment/             # handlers, service layer, state machine
│   ├── gateway/             # Gateway interface, mock, Razorpay implementation
│   ├── store/               # PostgreSQL queries
│   └── config/              # environment-based configuration
├── migrations/              # SQL migrations
├── docs/                    # architecture diagram, Postman collection
├── docker-compose.yml
├── .env.example
└── README.md
```

---

## Getting Started

### Prerequisites

- Go 1.22+
- Docker and docker-compose
- (Optional) A Razorpay or Stripe test account, plus ngrok to receive webhooks locally

### Run with Docker (recommended)

```bash
git clone https://github.com/<your-username>/payflow.git
cd payflow
cp .env.example .env        # then edit values
docker compose up --build
```

The API is now available at `http://localhost:8080`. Check it:

```bash
curl http://localhost:8080/health
```

### Run locally without Docker

```bash
docker compose up -d postgres
go run ./cmd/payment-service
```

### Run the tests

```bash
go test ./... -cover
```

---

## Configuration

All settings come from environment variables. Never commit real keys. Use `.env.example` as a template.

| Variable | Description | Example |
|---|---|---|
| `PORT` | HTTP port | `8080` |
| `DATABASE_URL` | PostgreSQL connection string | `postgres://payflow:payflow@postgres:5432/payflow?sslmode=disable` |
| `GATEWAY` | `mock` or `razorpay` | `mock` |
| `RAZORPAY_KEY_ID` | Test key ID | `rzp_test_xxxxx` |
| `RAZORPAY_KEY_SECRET` | Test key secret | `xxxxx` |
| `WEBHOOK_SECRET` | Used to verify webhook signatures | `xxxxx` |
| `REDIS_URL` | *(optional)* Redis address | `redis:6379` |

---

## API Reference

### Create a payment

`POST /payments`

Headers:
```
Content-Type: application/json
Idempotency-Key: 7c1f0a4e-5b1d-4e8a-9a0e-2f4d6c1b9a10
```

Request:
```json
{
  "amount": 500000,
  "currency": "INR",
  "reference_id": "bk_9f2a41",
  "callback_url": "http://booking-demo:8081/webhooks/payment"
}
```

> `amount` is in the smallest currency unit (paise), which avoids floating-point errors.

Response `201 Created`:
```json
{
  "id": "pay_3b7e90",
  "status": "PENDING",
  "amount": 500000,
  "currency": "INR",
  "reference_id": "bk_9f2a41",
  "gateway_order_id": "order_Nxxxxxxx",
  "created_at": "2026-12-01T08:30:00Z"
}
```

Idempotency behaviour:

| Situation | Result |
|---|---|
| New key | Payment created, `201` |
| Same key, same body | Original response returned, `200`, no new payment |
| Same key, different body | `422 Unprocessable Entity` |
| Missing key | `400 Bad Request` |

### Get a payment

`GET /payments/{id}` returns the payment and its current status.

### Refund a payment

`POST /refunds`

```json
{
  "payment_id": "pay_3b7e90",
  "amount": 500000,
  "reason": "booking cancelled"
}
```

Rules: only payments in `SUCCESS` or `PARTIALLY_REFUNDED` can be refunded, and the total refunded can never exceed the amount paid.

### Gateway webhook

`POST /webhooks/gateway`

Called by the gateway, not by your apps. PayFlow:

1. Verifies the HMAC signature header against `WEBHOOK_SECRET`.
2. Checks the gateway event ID and ignores it if already processed.
3. Updates the payment status and writes a ledger row in one transaction.
4. Notifies the caller's `callback_url`.

### Health

`GET /health` returns `200 OK`.

---

## Design Decisions

**Idempotency keys.** Networks fail and clients retry. Without protection, a retry could charge a customer twice. The key and a hash of the request body are stored with a unique constraint, so concurrent duplicates cannot both succeed.

**State machine.** Allowed transitions are defined in one place and enforced in the service layer. This prevents bugs such as marking a failed payment as successful because of a late webhook.

**Append-only ledger.** Every status change is inserted into `payment_events` and never updated or deleted. This gives a full audit trail and makes debugging disputes straightforward.

**Webhook safety.** Signatures are verified before any processing. Event IDs are stored to ignore duplicates, because gateways deliver webhooks at least once, not exactly once.

**Amounts as integers.** Money is stored as integer paise, never as floats.

**Gateway interface.** Business logic depends on a `Gateway` interface, not on Razorpay directly. A mock implementation makes tests fast and deterministic, and another gateway can be added without touching the core.

**Retries with backoff.** Callbacks to client apps are retried with exponential backoff, so a temporarily down client does not lose payment updates.

---

## Testing

```bash
go test ./... -cover
```

| Area | Type | Notes |
|---|---|---|
| State machine | Unit | All valid and invalid transitions |
| Idempotency | Integration | Same key N times produces exactly one payment row |
| Webhooks | Integration | Valid signature, bad signature, duplicate event |
| Refunds | Integration | Over-refund rejected, partial refunds sum correctly |

Coverage: **TBD %** (core logic)

---

## Monitoring

*(Optional, remove if not built.)*

PayFlow exposes Prometheus metrics at `/metrics`:

- `payflow_http_requests_total` (by route and status)
- `payflow_http_request_duration_seconds`
- `payflow_payments_total` (by final status)
- `payflow_webhook_events_total` (by result)

`docker compose up` also starts Prometheus (`:9090`) and Grafana (`:3000`) with a preloaded dashboard.

![Grafana dashboard](docs/grafana-dashboard.png)

---

## Load Test Results

*(Fill in with your own measured numbers. Remove this section if you did not run a load test.)*

Environment: **TBD** (e.g. laptop, 8 cores, PostgreSQL in Docker)
Tool: **k6 / hey**
Scenario: `POST /payments` with unique idempotency keys, mock gateway

| Metric | Result |
|---|---|
| Throughput | TBD req/s |
| p50 latency | TBD ms |
| p95 latency | TBD ms |
| p99 latency | TBD ms |
| Error rate | TBD % |

---

## Demo: Booking App

`cmd/booking-demo` is a small mock ticket-booking service that uses PayFlow, to show the full end-to-end flow. It uses seeded fake flights and has no real airline integration.

| Endpoint | Purpose |
|---|---|
| `POST /bookings` | Validate flight and seats, create booking as `PENDING_PAYMENT`, amount calculated on the server |
| `POST /bookings/{id}/pay` | Call PayFlow to start the payment |
| `POST /webhooks/payment` | Receive PayFlow's result and set `CONFIRMED` or `FAILED` |
| `GET /bookings/{id}` | Check booking status |

Bookings not paid within 15 minutes expire automatically through a background goroutine.

**Try the full flow**

```bash
# 1. create a booking
curl -X POST localhost:8081/bookings \
  -H "Content-Type: application/json" \
  -d '{"flight_id":"AI-101","passenger_name":"Rahul Sharma","passenger_email":"rahul@example.com","seats":1}'

# 2. pay for it
curl -X POST localhost:8081/bookings/<booking_id>/pay

# 3. check status
curl localhost:8081/bookings/<booking_id>
```

---

## Roadmap

- [ ] Message queue (RabbitMQ or NATS) for payment events
- [ ] Multiple gateway support with automatic fallback
- [ ] Reconciliation job comparing the ledger with gateway records
- [ ] LLM-based endpoint that explains a failed payment in plain language for support teams

---

## Author

**Divij Arora**, Backend Developer (Go)
[LinkedIn](https://www.linkedin.com/in/divij-arora-203064193/) · [GitHub](https://github.com/<your-username>)

---

> **Note:** PayFlow is a learning and portfolio project. It uses gateway test mode only, does not handle real card data, and is not PCI-compliant.
