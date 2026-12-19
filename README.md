# Unseen Talent — Core Hiring Service (`unseen-backend`)

Deterministic Go backend powering **Unseen Talent**'s pedigree-blind hiring engine.  
Companion AI / Multi-LoRA repository: **[`sohail-kustagi/unseen-ai`](https://github.com/sohail-kustagi/unseen-ai)**

---

## Key Architecture Guarantees

* **Dual-Schema PostgreSQL PII Isolation (`migrations/0001_init_schemas.up.sql`):**
  * `core_identity` (`go_core_rw` **only**): `users`, AES-256-GCM encrypted `candidate_pii_vault`, `companies`, and immutable `reveal_audit_log`.
  * `blind_assessment`: `blind_profiles`, `vacancies`, `assessment_sessions`, `assessment_turns`, `scorecards`, and `shortlists` with `pgvector` HNSW cosine indexes.
  * The Python AI plane (`py_ai_rw`) has **`REVOKE ALL ON SCHEMA core_identity`**.
* **Two-Stage Deterministic + `pgvector` Hybrid Candidate Ranker (`internal/ranker/`):**
  * **Stage 1 (Eligibility Gate):** Latest completed scorecard for `role_track`, `canonical_total >= min_verified_total`, `integrity_tier != 'FLAGGED_HIGH'`, and canonicalized `must_have_skills` match (`Postgres` ↔ `PostgreSQL`, `Golang` ↔ `Go`, etc.).
  * **Stage 2 (Explainable Score):** Combines recruiter-weighted 4-dimension rubric scores ($\alpha$, default `0.65`) with `pgvector` HNSW cosine similarity ($1 - \alpha$) plus a capped `nice_to_have` bonus (`<= 0.05`). Institutional pedigree, names, GPAs, and emails are physically absent from ranking queries.
* **Mutual Opt-In Identity Reveal:** Recruiters receive `403 Forbidden` on `/api/v1/reveals/{vacancy_id}/{candidate_id}` until the candidate consents; every reveal writes an audit record to `core_identity.reveal_audit_log`.
* **Auth & Crypto:** Argon2id password hashing, HS256 JWT RBAC (`CANDIDATE` / `RECRUITER`), AES-256-GCM vault encryption, and HMAC-SHA256 handle parity (`CAND-XXXXXX`) with `unseen-ai`.

---

## API Surface (`:8080`)

| Method & Route | Auth Scope | Purpose |
| :--- | :--- | :--- |
| `GET /health` | Public | Service & PostgreSQL readiness check |
| `POST /api/v1/auth/register` / `login` | Public | Argon2id account creation & HS256 JWT issuance |
| `GET /api/v1/auth/me` | Authenticated | Current user / company profile |
| `POST /api/v1/companies`, `GET /api/v1/companies/me` | `RECRUITER` | Recruiter company profile management |
| `POST /api/v1/vacancies`, `GET /api/v1/vacancies{,/{id}}` | Auth / `RECRUITER` | Create & list vacancies vectorized via `unseen-ai` |
| `GET /api/v1/vacancies/{id}/rankings` | `RECRUITER` | Deterministic + `pgvector` blind ranked shortlist |
| `GET /api/v1/vacancies/{id}/candidates/{candidate_id}/evidence` | `RECRUITER` | Zero-PII scorecard, quotes, and transcript drawer |
| `POST /api/v1/vacancies/{id}/shortlist/{candidate_id}` | `RECRUITER` | Shortlist candidate & unlock JD mock prep |
| `GET /api/v1/reveals/invites` | `CANDIDATE` | Shortlist notifications & JD prep status |
| `POST /api/v1/reveals/{vacancy_id}/consent` | `CANDIDATE` | Consent to identity reveal (writes audit log) |
| `GET /api/v1/reveals/{vacancy_id}/{candidate_id}` | `RECRUITER` | Decrypt contact PII (403 before consent) |
| `POST /internal/v1/vault/resume-meta` | Internal | Mirrors encrypted resume path & 90-day TTL |

---

## Quickstart

```bash
# 1. Start PostgreSQL 16 + pgvector & Redis 7, and apply dual-schema migrations
./deploy/up_infra.sh

# 2. Run unit tests (crypto, auth, hybrid ranker)
go test ./internal/... -v

# 3. Build & run server on :8080 (reads config/settings.yaml; no .env files used)
go build -o bin/core-go ./cmd/server
./bin/core-go
```

For full end-to-end cross-service testing (including `TestEndToEndCrossServiceHiringAndRevealFlow`), start the companion [`unseen-ai`](https://github.com/sohail-kustagi/unseen-ai) FastAPI service on `:8000` and run `go test ./... -v`.

---

## Documentation

* **[ARCHITECTURE.md](ARCHITECTURE.md)** — Master system architecture, dual-schema DDL, and ranking math
* **[FRONTEND_SPEC.md](FRONTEND_SPEC.md)** — React client routes, TypeScript contracts, and MSW integration guide
* **[deploy/DEMO_CREDENTIALS.md](deploy/DEMO_CREDENTIALS.md)** — Seeded demo stories verifying `0.0000` Tier-1 vs. Tier-3 parity
