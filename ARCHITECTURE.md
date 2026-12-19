# Unseen Talent — Finalized Production & Deep-Tech Reference Architecture

> **Architecture Status:** v1.0 Finalized (Production / Deep-Tech Grant Baseline + Hybrid Colab GPU Execution Bridge)  
> **Core Thesis:** Eliminate institutional pedigree and keyword-ATS bias via a **hardware-isolated Blind PII Boundary**, a **single-backbone Multi-LoRA serving engine (`Qwen3-8B` + `xgrammar`)**, **GRPO rubric-aligned grading**, and **deterministic + `pgvector` hybrid ranking**.

---

## 1. Architectural Refinements Locked in v1.0

To harden the initial draft into a defensible, production-grade Deep-Tech architecture, six structural decisions are locked:

1. **Database-Level PII Isolation (`core_identity` vs. `blind_assessment` Schemas):**  
   Identity data and assessment data live in separate PostgreSQL schemas governed by distinct DB credentials. The Python AI service (`py_ai_rw` role) has **zero `SELECT` privileges** on `core_identity`. Even under prompt injection, the AI plane physically cannot read candidate names, emails, or college names. Recruiters view opaque handles (`CANDIDATE-7F3A`) until an audited shortlist reveal transition occurs in Go Core.
2. **Explicit Sync Interview vs. Async Grading Split:**  
   Live 5–8 turn interviews run synchronously through FastAPI (`interviewer-lora`, `< 1.8s` TTFT) backed by Redis session auto-save. Final transcript evaluation and coaching run asynchronously via **Redis Streams (`stream:grading_jobs`)** consumed by dedicated Python Grading Workers (`grader-lora` → deterministic quote verifier → `coach-lora`) with real-time **Server-Sent Events (SSE)** status push.
3. **Anti-Hallucination Evidence Verification:**  
   `grader-lora` is constrained via `xgrammar` to emit a `cited_evidence_quote` per rubric dimension. Before a scorecard is persisted, a deterministic verifier checks fuzzy substring alignment ($\ge 0.85$ token overlap) against the candidate's actual transcript turns—rejecting and retrying any fabricated citation.
4. **Canonical Unweighted Scorecards + Dynamic Vacancy Ranking:**  
   Candidates complete *one* assessment per role track, producing canonical 0–3 scores across four rubric dimensions. Go Core applies each recruiter's custom `rubric_weights_json` dynamically at query time alongside `pgvector` HNSW cosine similarity.
5. **Single DDL Migration Owner & Unified Embedding Endpoint:**  
   **Go Core (`golang-migrate`)** is the sole owner of PostgreSQL schema migrations to prevent Go/Python split-brain. Vector generation (`BAAI/bge-m3` or `Qwen3-Embedding-0.6B`) runs as an internal embedding microservice inside the Python plane so both candidate skills and recruiter JDs share an identical `embedding_version`.
6. **Pragmatic MCP Placement:**  
   Within the live 5–8 turn interview loop, the Python State Machine invokes MCP tool handlers *in-process* to deterministically inject compact context (`< 1,500 tokens`), avoiding fragile multi-hop tool calls on 4B/8B models while still exposing a standard **MCP Streamable HTTP server** for external ATS, recruiter copilot, and bias-audit integrations.

---

## 2. Full System Architecture (Online Runtime + Offline MLOps Plane)

```mermaid
flowchart TB
    subgraph CLIENT["1. Client Layer (TypeScript / React)"]
        UI_C["Candidate Portal<br/>(Resume Upload, Distraction-Free Q&A,<br/>Redis Auto-Save, SSE Status, Gap Report)"]
        UI_R["Recruiter Dashboard<br/>(Vacancy & Weight Builder, Blind Scorecards,<br/>Hybrid Ranked Shortlist, Audited Reveal)"]
    end

    subgraph EDGE["2. Edge Gateway & Auth"]
        GW["API Gateway / Reverse Proxy (Caddy / Envoy)<br/>(TLS, JWT Scope Enforcement, GPU Rate Limiter, SSE Pass-Through)"]
    end

    subgraph CORE["3. Core Hiring Service (Golang — Strict Determinism)"]
        G_AUTH["Auth, RBAC &<br/>PII Reveal Controller"]
        G_JD["Company & Vacancy<br/>Rubric Manager"]
        G_RANK["Two-Stage Hybrid Ranker<br/>(Must-Have Filter + Rubric + pgvector)"]
        G_MIG["golang-migrate<br/>(Sole DDL Migration Owner)"]
    end

    subgraph AI_ORCH["4. AI Orchestration Plane (Python / FastAPI)"]
        P_SCRUB["Two-Stage Blind Scrubber<br/>(Regex/Gazetteer + GLiNER NER<br/>+ Zero-Leak Quarantine Gate)"]
        P_SM["Adaptive Interview<br/>State Machine (5–8 Turns)"]
        P_MCP["Context & MCP Server<br/>(In-Process Context + External MCP HTTP)"]
        P_WORK["Async Grading Worker Pool<br/>(Redis Streams Consumer +<br/>Quote Substring & Anti-Cheat Verifier)"]
        P_EMB["Unified Embedding Service<br/>(Qwen3-Embedding-0.6B / bge-m3<br/>CPU/ONNX or GPU)"]
    end

    subgraph SERVE["5. Custom Model Serving Plane (vLLM / Colab GPU Bridge / Local GGUF)"]
        VLLM["vLLM OpenAI-Compatible Engine<br/>(Frozen Base: Qwen3-8B / Qwen3-4B)<br/>+ xgrammar Strict JSON Schema Decoding"]
        L1["Adapter: interviewer-lora<br/>(SFT — Adaptive Probing)"]
        L2["Adapter: grader-lora<br/>(SFT + GRPO — Rubric & Parity)"]
        L3["Adapter: coach-lora<br/>(SFT — Gap & Prep Plan)"]
        VLLM --- L1
        VLLM --- L2
        VLLM --- L3
    end

    subgraph DATA["6. Data, Queue & Storage Layer"]
        subgraph PG_CLUSTER["PostgreSQL 16 + pgvector (HNSW)"]
            PG_ID[("Schema: core_identity<br/>(Go-Only Access)<br/>users, pii_vault, companies,<br/>reveal_audit_log")]
            PG_BLIND[("Schema: blind_assessment<br/>(Shared Controlled Access)<br/>blind_profiles, vacancies, sessions,<br/>turns, scorecards, shortlists")]
        end
        REDIS[("Redis 7 + Redis Streams<br/>Session State Auto-Save,<br/>stream:grading_jobs, SSE Pub/Sub")]
        OBJ[("Object Storage (S3 / MinIO)<br/>AES-256 Encrypted Raw Resumes<br/>(90-Day Lifecycle Purge)")]
    end

    subgraph MLOPS["7. Offline Custom Model Training & Audit Plane (Unsloth / Colab GPU)"]
        M_DATA["Dataset Builder<br/>(Synthetic + Calibrated Transcripts<br/>+ Hard-Negative Hinglish/Buzzword Pairs)"]
        M_SFT["Stage 1: Unsloth 4-bit QLoRA SFT<br/>(interviewer, grader, coach)"]
        M_GRPO["Stage 2: Unsloth GRPO Alignment<br/>(grader-lora: Format + Proximity + Parity Rewards)"]
        M_GATE["Automated CI Bias & Quality Gate<br/>(0% Tier-1/3 Drift, ≤5% SD, ρ ≥ 0.80)"]
        M_REG[("Model & Adapter Registry<br/>(HF Hub Private / S3:<br/>Safetensors + GGUF Q4_K_M)")]
        M_DATA --> M_SFT --> M_GRPO --> M_GATE --> M_REG
    end

    UI_C & UI_R --> GW
    GW -->|Auth, JDs, Ranking, Reveal| G_AUTH & G_JD & G_RANK
    GW -->|Upload, Live Q&A, SSE| P_SCRUB & P_SM

    G_AUTH -->|Exclusive Read/Write| PG_ID
    G_JD & G_RANK <-->|SQL + HNSW Vector Search| PG_BLIND
    G_JD -->|Vectorize JD| P_EMB

    P_SCRUB -->|Encrypted Raw PDF| OBJ
    P_SCRUB -->|PII Vault Tokenization via Go Internal RPC| G_AUTH
    P_SCRUB -->|Vectorize Blind Claims| P_EMB
    P_SCRUB -->|Write Blind Profile| PG_BLIND

    P_SM <-->|Turn State & Auto-Save| REDIS
    P_SM <-->|Grounded Context| P_MCP
    P_SM <-->|lora=interviewer| VLLM
    P_SM -->|Enqueue Final Transcript| REDIS

    REDIS -->|stream:grading_jobs| P_WORK
    P_WORK <-->|lora=grader & lora=coach| VLLM
    P_WORK -->|Write Verified Scorecard| PG_BLIND
    P_WORK -->|Publish Completion Event| REDIS
    P_EMB -->|1024-d Embeddings| PG_BLIND

    M_REG -.->|Versioned Adapter Load| VLLM
    PG_BLIND -.->|Opt-In Anonymized Calibration Loop| M_DATA
```

---

## 3. Trust Boundaries & Zero-Leak PII Scrubbing Pipeline

The **Blind PII & Pedigree Boundary** is the core legal and scientific guarantee of Unseen Talent.

### 3.1 Dual-Schema Database Isolation

| PostgreSQL Schema | Allowed DB Role | Services Connected | Stored Entities |
| :--- | :--- | :--- | :--- |
| `core_identity` | `go_core_rw` **only** | Go Core Hiring Service | `users`, `candidate_pii_vault`, `companies`, `reveal_audit_log` |
| `blind_assessment` | `go_core_rw`, `py_ai_rw` | Go Core (read/write JDs & shortlists, read scorecards), Python AI (read/write profiles, sessions, scorecards) | `blind_profiles`, `skill_taxonomy`, `vacancies`, `assessment_sessions`, `assessment_turns`, `scorecards`, `shortlists` |

> [!IMPORTANT]
> `REVOKE ALL ON SCHEMA core_identity FROM py_ai_rw;` is enforced in migration `0001_init_roles.up.sql`. The AI Orchestrator only ever receives `candidate_uuid` (UUIDv7) and `public_handle` (e.g., `CAND-94B1`).

### 3.2 Three-Stage Resume Ingestion & Scrubber Flow

1. **Text Extraction & Metadata Purge:** Raw PDF/DOCX metadata (author, creator, filesystem path, embedded hyperlinks containing LinkedIn/GitHub usernames) is stripped first. Encrypted raw binary is uploaded to S3/MinIO with an S3 Object Lifecycle rule (`Expiration: 90 days`).
2. **Deterministic + Neural Scrubbing:**
   - **Pass 1 (Deterministic Regex & Gazetteer):** Strips emails, phone numbers, URLs/handles, pin codes, GPA/CGPA/percentage patterns, and matches against an exhaustive Indian + global university/college gazetteer (NIRF, AICTE, UGC, IIT/NIT/IIIT/BITS, state universities, common abbreviations).
   - **Pass 2 (Local NER — GLiNER / SpaCy):** Strips residual `PERSON`, `ORG` (educational institutions), `GPE`/`LOC`, and `DEMOGRAPHIC` spans, replacing them with canonical placeholders (`[CANDIDATE]`, `[INSTITUTION_REDACTED]`, `[LOCATION_REDACTED]`). Employer company names are optionally normalized to `[EMPLOYER_TIER_REDACTED — SaaS/Fintech/etc.]` if configured for strict blind mode.
3. **Zero-Leakage Quarantine Validator:** Before persisting `blinded_claims_json` or calling `P_EMB` / `vLLM`, a verification pass checks that neither the user's registered name/email tokens nor gazetteer college tokens survive in the extracted skill/project claims. If a collision is detected, it is hard-masked before insertion.

---

## 4. End-to-End Runtime Sequence Flows

### 4.1 Adaptive Interview & Async Grading Flow

```mermaid
sequenceDiagram
    autonumber
    actor C as Candidate UI
    participant GW as API Gateway
    participant SM as FastAPI State Machine
    participant R as Redis (State + Streams)
    participant V as vLLM (Qwen3 Multi-LoRA)
    participant W as Python Grading Worker
    participant PG as Postgres (blind_assessment)

    C->>GW: POST /api/v1/assessments/{id}/turn (answer, latency_ms, paste_count)
    GW->>SM: Forward validated candidate JWT + payload
    SM->>R: Atomic append turn + auto-save telemetry
    alt Turns < Max Turns (5..8) and Stopping Criterion Not Met
        SM->>SM: Update adaptive difficulty & probe state (Concept -> Edge Case / Debug)
        SM->>V: ChatCompletion (model="interviewer-lora", temp=0.35, xgrammar NextTurnSchema)
        V-->>SM: {next_question, target_dimension, probe_reason}
        SM->>R: Persist assistant question turn
        SM-->>C: 200 OK {turn_index, next_question, progress}
    else Final Turn Completed
        SM->>PG: Flush full assessment_turns + status='GRADING_QUEUED'
        SM->>R: XADD stream:grading_jobs {session_id, role_track, rubric_id}
        SM-->>C: 202 Accepted {status: "GRADING_QUEUED", sse_url: "/api/v1/assessments/{id}/events"}
        C->>GW: GET /api/v1/assessments/{id}/events (SSE Subscribe)
        R->>W: XREADGROUP group:graders stream:grading_jobs
        W->>V: ChatCompletion (model="grader-lora", temp=0.0, xgrammar ScorecardSchema)
        V-->>W: Structured 4D scores (0-3) + cited_evidence_quotes
        W->>W: Deterministic Quote Substring Check & Anti-Cheat Signal Aggregation
        W->>V: ChatCompletion (model="coach-lora", temp=0.3, xgrammar CoachingPlanSchema)
        V-->>W: {rejection_risks, skill_gaps, learning_plan}
        W->>PG: INSERT scorecards (with adapter_version & rubric_hash) + UPDATE session='COMPLETED'
        W->>R: PUBLISH sse:session:{id} {status: "COMPLETED", scorecard_id}
        R-->>C: SSE Event: assessment.completed
    end
```

### 4.2Adaptive State Machine Transition Logic

Rather than letting an 8B model improvise an unstructured chat, `P_SM` enforces a deterministic finite state graph over $T \in [5, 8]$ turns:

| Turn Window | State | Objective | Escalation / Fallback Rule |
| :--- | :--- | :--- | :--- |
| **Turn 1** | `CLAIM_ANCHOR` | Select top claimed project/skill from `blinded_claims_json`; ask architectural ownership question. | Always starts at difficulty `L2` (Applied). |
| **Turns 2–3** | `DEPTH_OR_BUZZWORD_PROBE` | Verify implementation reality vs. memorized buzzwords. | If candidate names tools without mechanism, transition to `FUNDAMENTAL_DRILL` (`L1`). If solid, escalate to `FAILURE_MODE_DEBUG` (`L3`). |
| **Turns 4–5** | `DEBUG_AND_TRADEOFFS` | Present concrete production bug, bottleneck, or constraint shift tied to the role rubric. | Evaluates `problem_solving_debugging` and `system_tradeoffs`. |
| **Turn 6** | `CONSISTENCY_CHECK` | Lightweight anti-cheat probe referencing a specific choice the candidate made in Turn 2 or 4. | High latency + generic LLM-styled answer earlier + failure to explain own choice increments `consistency_flag`. |
| **Turns 7–8** | `RUBRIC_COVERAGE_CLOSE` | Triggered only if one of the 4 rubric dimensions still has `< 2` independent evidence signals. | Terminates early at Turn 6 if all 4 dimensions have high-confidence signal coverage. |

---

## 5. Production Database Schema & Ownership Matrix

**Migration Authority:** `services/core-go/migrations/` (`golang-migrate`).  
**Vector Extension:** `CREATE EXTENSION IF NOT EXISTS vector;` (`pgvector` 0.7+ with HNSW indexes).

### 5.1 `core_identity` Schema (Go Core Exclusive)

```sql
CREATE SCHEMA IF NOT EXISTS core_identity;

CREATE TABLE core_identity.users (
    id                UUID PRIMARY KEY, -- UUIDv7
    role              VARCHAR(20) NOT NULL CHECK (role IN ('CANDIDATE', 'RECRUITER', 'ADMIN')),
    email_hmac        BYTEA UNIQUE NOT NULL, -- Deterministic lookup hash
    password_hash     TEXT NOT NULL,         -- Argon2id
    visibility_opt_in BOOLEAN NOT NULL DEFAULT TRUE,
    training_opt_in   BOOLEAN NOT NULL DEFAULT FALSE,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE core_identity.candidate_pii_vault (
    user_id                  UUID PRIMARY KEY REFERENCES core_identity.users(id) ON DELETE CASCADE,
    public_handle            VARCHAR(24) UNIQUE NOT NULL, -- e.g. 'CAND-7F3A9C'
    encrypted_full_name      BYTEA NOT NULL,              -- AES-256-GCM via Go KMS key
    encrypted_email          BYTEA NOT NULL,
    encrypted_phone          BYTEA,
    raw_resume_s3_key        TEXT,
    raw_resume_expires_at    TIMESTAMPTZ,                 -- 90-day TTL mirror
    institution_tier_audit   SMALLINT CHECK (institution_tier_audit IN (1, 2, 3)), -- Optional encrypted aggregate fairness audit tag; NEVER exposed to APIs or AI
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE core_identity.companies (
    id          UUID PRIMARY KEY,
    owner_id    UUID NOT NULL REFERENCES core_identity.users(id),
    name        TEXT NOT NULL,
    domain      TEXT,
    verified    BOOLEAN NOT NULL DEFAULT FALSE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE core_identity.reveal_audit_log (
    id              UUID PRIMARY KEY,
    vacancy_id      UUID NOT NULL,
    candidate_id    UUID NOT NULL REFERENCES core_identity.users(id),
    recruiter_id    UUID NOT NULL REFERENCES core_identity.users(id),
    reveal_reason   VARCHAR(40) NOT NULL CHECK (reveal_reason IN ('SHORTLIST_MUTUAL_OPT_IN', 'INTERVIEW_INVITE')),
    revealed_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```

### 5.2 `blind_assessment` Schema (Table-Scoped Ownership)

| Table | Write Owner | Read Access | Purpose |
| :--- | :--- | :--- | :--- |
| `blind_profiles` | Python AI | Python AI, Go Core | Scrubbed claims JSON, verified skill tags, 1024-d `skill_embedding` |
| `vacancies` | Go Core | Go Core, Python AI | Role track, must-have skill IDs, custom 4D rubric weights, 1024-d `jd_embedding` |
| `assessment_sessions` | Python AI | Python AI, Go Core | Track, state machine cursor, anti-cheat summary signals |
| `assessment_turns` | Python AI | Python AI, Go Core | Full blind Q&A transcript, per-turn latency & paste telemetry |
| `scorecards` | Python AI | Go Core, Python AI | Canonical 4D scores (0–3), verified quotes, coaching plan, `adapter_version` |
| `shortlists` | Go Core | Go Core, Python AI (prep flag) | Hybrid match score breakdown, status (`RANKED`, `INVITED`, `REVEALED`), `jd_prep_unlocked` |

```sql
CREATE SCHEMA IF NOT EXISTS blind_assessment;

CREATE TABLE blind_assessment.blind_profiles (
    candidate_id        UUID PRIMARY KEY, -- Logical FK to core_identity.users(id), enforced via Go RPC on creation
    public_handle       VARCHAR(24) UNIQUE NOT NULL,
    primary_track       VARCHAR(32) NOT NULL CHECK (primary_track IN ('BACKEND', 'FRONTEND', 'DATA', 'QA', 'DEVOPS')),
    blinded_claims_json JSONB NOT NULL,   -- Structured projects, claimed skills, experience duration (no org/college PII)
    extracted_skills    TEXT[] NOT NULL,
    scrubber_version    VARCHAR(32) NOT NULL,
    embedding_version   VARCHAR(32) NOT NULL,
    skill_embedding      vector(384) NOT NULL, -- 384-d BAAI/bge-small-en-v1.5 ONNX CPU baseline (1024-d in GPU prod)
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_blind_profiles_embedding
    ON blind_assessment.blind_profiles
    USING hnsw (skill_embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 128);

CREATE TABLE blind_assessment.vacancies (
    id                  UUID PRIMARY KEY,
    company_id          UUID NOT NULL,
    title               TEXT NOT NULL,
    role_track          VARCHAR(32) NOT NULL,
    must_have_skills    TEXT[] NOT NULL DEFAULT '{}',
    nice_to_have_skills TEXT[] NOT NULL DEFAULT '{}',
    min_verified_total  NUMERIC(4,2) NOT NULL DEFAULT 6.00, -- Out of 12.00
    rubric_weights_json JSONB NOT NULL, -- {"fundamentals":0.30,"problem_solving":0.35,"tradeoffs":0.20,"clarity":0.15}
    alpha_rubric_weight NUMERIC(3,2) NOT NULL DEFAULT 0.65 CHECK (alpha_rubric_weight BETWEEN 0.40 AND 0.90),
    blind_jd_summary    TEXT NOT NULL,
    embedding_version   VARCHAR(32) NOT NULL,
    jd_embedding        vector(384) NOT NULL, -- 384-d BAAI/bge-small-en-v1.5 ONNX CPU baseline (1024-d in GPU prod)
    status              VARCHAR(20) NOT NULL DEFAULT 'OPEN',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_vacancies_embedding
    ON blind_assessment.vacancies
    USING hnsw (jd_embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 128);

CREATE TABLE blind_assessment.assessment_sessions (
    id                  UUID PRIMARY KEY,
    candidate_id        UUID NOT NULL REFERENCES blind_assessment.blind_profiles(candidate_id),
    role_track          VARCHAR(32) NOT NULL,
    rubric_version      VARCHAR(32) NOT NULL,
    status              VARCHAR(24) NOT NULL CHECK (status IN ('IN_PROGRESS', 'GRADING_QUEUED', 'COMPLETED', 'FAILED', 'EXPIRED')),
    current_turn        SMALLINT NOT NULL DEFAULT 0,
    max_turns           SMALLINT NOT NULL DEFAULT 7,
    cheat_signals_json  JSONB NOT NULL DEFAULT '{}', -- paste_events, tab_blur_count, latency_zscore, consistency_pass
    integrity_tier      VARCHAR(16) NOT NULL DEFAULT 'CLEAN' CHECK (integrity_tier IN ('CLEAN', 'REVIEW', 'FLAGGED_HIGH')),
    started_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at        TIMESTAMPTZ
);

CREATE TABLE blind_assessment.assessment_turns (
    id                  UUID PRIMARY KEY,
    session_id          UUID NOT NULL REFERENCES blind_assessment.assessment_sessions(id) ON DELETE CASCADE,
    turn_index          SMALLINT NOT NULL,
    target_dimension    VARCHAR(32) NOT NULL,
    difficulty_level    SMALLINT NOT NULL CHECK (difficulty_level BETWEEN 1 AND 3),
    question_text       TEXT NOT NULL,
    answer_text         TEXT,
    response_latency_ms INTEGER,
    paste_char_ratio    NUMERIC(4,3) DEFAULT 0.000,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (session_id, turn_index)
);

CREATE TABLE blind_assessment.scorecards (
    id                      UUID PRIMARY KEY,
    session_id              UUID UNIQUE NOT NULL REFERENCES blind_assessment.assessment_sessions(id),
    candidate_id            UUID NOT NULL REFERENCES blind_assessment.blind_profiles(candidate_id),
    role_track              VARCHAR(32) NOT NULL,
    score_fundamentals      SMALLINT NOT NULL CHECK (score_fundamentals BETWEEN 0 AND 3),
    score_problem_solving   SMALLINT NOT NULL CHECK (score_problem_solving BETWEEN 0 AND 3),
    score_system_tradeoffs  SMALLINT NOT NULL CHECK (score_system_tradeoffs BETWEEN 0 AND 3),
    score_logic_clarity     SMALLINT NOT NULL CHECK (score_logic_clarity BETWEEN 0 AND 3),
    canonical_total         SMALLINT GENERATED ALWAYS AS (
        score_fundamentals + score_problem_solving + score_system_tradeoffs + score_logic_clarity
    ) STORED, -- 0..12
    evidence_citations_json JSONB NOT NULL, -- Per-dimension verbatim quote + turn_index + verifier_overlap_score
    verified_skills_json    JSONB NOT NULL, -- {"postgresql": 2.8, "concurrency": 2.5, ...}
    strengths_json          JSONB NOT NULL,
    rejection_risks_json    JSONB NOT NULL,
    learning_plan_json      JSONB NOT NULL,
    grader_adapter_version  VARCHAR(64) NOT NULL,
    coach_adapter_version   VARCHAR(64) NOT NULL,
    rubric_hash             CHAR(64) NOT NULL,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE blind_assessment.shortlists (
    vacancy_id          UUID NOT NULL REFERENCES blind_assessment.vacancies(id) ON DELETE CASCADE,
    candidate_id        UUID NOT NULL REFERENCES blind_assessment.blind_profiles(candidate_id),
    scorecard_id        UUID NOT NULL REFERENCES blind_assessment.scorecards(id),
    weighted_rubric_norm NUMERIC(5,4) NOT NULL, -- 0.0000..1.0000
    vector_similarity   NUMERIC(5,4) NOT NULL, -- 0.0000..1.0000
    final_match_score   NUMERIC(5,4) NOT NULL, -- 0.0000..1.0000
    status              VARCHAR(24) NOT NULL DEFAULT 'RANKED' CHECK (status IN ('RANKED', 'SHORTLISTED', 'CANDIDATE_ACCEPTED', 'REVEALED', 'REJECTED')),
    jd_prep_unlocked    BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (vacancy_id, candidate_id)
);
```

---

## 6. Deterministic + Semantic Hybrid Ranking Engine (Go Core)

Go Core computes candidate rankings without LLM calls, ensuring sub-50ms deterministic reproducibility and zero pedigree leakage.

### Stage 1: Hard Eligibility Filter (SQL + Integrity Gate)
1. Latest completed `scorecards` for matching `role_track`.
2. `canonical_total >= vacancies.min_verified_total`.
3. `assessment_sessions.integrity_tier != 'FLAGGED_HIGH'`.
4. Candidate's `extracted_skills` / `verified_skills_json` satisfies mandatory `must_have_skills`.

### Stage 2: Hybrid Scoring Equation
For candidate $c$ and vacancy $v$ with normalized rubric weights $\mathbf{w}_v = (w_1, w_2, w_3, w_4)$ where $\sum_{k=1}^4 w_k = 1$ and weighting coefficient $\alpha \in [0.40, 0.90]$ (default $\alpha = 0.65$):

$$R(c, v) = \sum_{k=1}^{4} w_{v,k} \cdot \left(\frac{s_{c,k}}{3.0}\right)$$

$$V(c, v) = \max\left(0,\; 1 - d_{\cos}(\mathbf{e}_c, \mathbf{e}_v)\right)$$

$$S_{\text{match}}(c, v) = \alpha \cdot R(c, v) + (1 - \alpha) \cdot V(c, v) + \beta_{\text{nice}}(c, v)$$

where $\beta_{\text{nice}}(c, v) \in [0, 0.05]$ is a capped tie-breaker bonus for verified `nice_to_have_skills`, clamped to $[0, 1]$. Every recruiter shortlist response includes the exact explainable decomposition: `(weighted_rubric_norm, vector_similarity, dimension_breakdown, cited_transcript_quotes)`.

---

## 7. Inter-Service API & Internal Contracts

### 7.1 External Gateway Routes

| Prefix | Upstream Service | Auth Scope | Key Endpoints |
| :--- | :--- | :--- | :--- |
| `/api/v1/auth/*` | Go Core (`:8080`) | Public / Refresh | `POST /register`, `POST /login`, `POST /token/refresh` |
| `/api/v1/vacancies/*` | Go Core (`:8080`) | `recruiter` | `POST /` (create JD), `GET /{id}/rankings`, `POST /{id}/shortlist/{cand_id}` |
| `/api/v1/reveals/*` | Go Core (`:8080`) | `candidate` / `recruiter` | `POST /{vacancy_id}/consent` (candidate accepts invite), `GET /{vacancy_id}/{cand_id}` (recruiter views unlocked PII) |
| `/api/v1/resumes/*` | Python AI (`:8000`) | `candidate` | `POST /upload` (multipart PDF -> scrub -> blind profile) |
| `/api/v1/assessments/*` | Python AI (`:8000`) | `candidate` | `POST /start`, `POST /{id}/turn`, `GET /{id}/events` (SSE), `GET /{id}/report` |
| `/api/v1/prep/*` | Python AI (`:8000`) | `candidate` | `POST /{vacancy_id}/mock` (unlocked when `shortlists.jd_prep_unlocked = true`) |
| `/mcp` | Python AI (`:8000`) | Internal / `mcp_auditor` | Read-only MCP tools (`get_role_rubric`, `get_skill_taxonomy`, `verify_evidence`) |

### 7.2 Internal Service-to-Service Endpoints (mTLS / Internal Docker Network)

- **Go Core → Python Embedding Service (`POST http://ai-orchestrator:8000/internal/v1/embed`):**  
  Accepts `{ "texts": [...], "input_type": "jd" | "candidate_claims" }`, returns `{ "embeddings": [[...1024 floats...]], "embedding_version": "qwen3-emb-0.6b-v1" }`.
- **Python Scrubber → Go Identity Vault (`POST http://core-go:8080/internal/v1/vault/resume-meta`):**  
  Registers `raw_resume_s3_key` and `90d` expiry against `candidate_id` in `core_identity.candidate_pii_vault` and returns the candidate's opaque `public_handle`.

---

## 8. Deployment Topologies: Full Production vs. "Few-Days Google Colab GPU Bridge"

Because you currently have **local Linux compute + temporary Google Colab GPU sessions** for a multi-day sprint/evaluation, the architecture cleanly supports **zero-code-change switching** between a Hybrid Colab GPU Bridge today and self-hosted GPU clusters in production via a single `inference_config.yaml` target.

### 8.1 Topology A: Immediate Execution — Local Stateful Stack + Colab Multi-LoRA GPU Bridge

```mermaid
flowchart LR
    subgraph LOCAL["Local Linux Host (/home/cipher/unseen talent — Docker Compose)"]
        UI["React Client (:5173)"]
        GW["Caddy Gateway (:80)"]
        GO["Go Core Service (:8080)"]
        PY["FastAPI AI + Scrubber (:8000)"]
        EMB_CPU["Local ONNX Embedding<br/>(Qwen3-Embedding-0.6B / bge-m3<br/>~1.1 GB RAM on CPU)"]
        PG[("Postgres 16 + pgvector")]
        RD[("Redis 7 Streams")]
        MN[("MinIO S3")]
        GGUF["Optional Local Fallback:<br/>llama.cpp / Ollama GGUF Q4_K_M"]

        UI --> GW --> GO & PY
        GO --> PG
        GO & PY --> EMB_CPU
        PY --> PG & RD & MN
        PY -.->|Auto-Failover if Colab Offline| GGUF
    end

    subgraph COLAB["Google Colab GPU Runtime (T4 15GB / L4 24GB / A100)"]
        CF["cloudflared Tunnel<br/>(TLS + Bearer Auth Header)"]
        VLLM_C["vLLM Multi-LoRA Server<br/>Base: Qwen3-8B (AWQ/4-bit) or Qwen3-4B<br/>+ xgrammar Guided JSON"]
        HF[("Hugging Face Private Hub<br/>interviewer-lora-v1<br/>grader-lora-v1<br/>coach-lora-v1")]
        CF --> VLLM_C
        HF -->|Snapshot Download on Boot (~45s)| VLLM_C
    end

    PY ==>|"HTTPS OpenAI /v1/chat/completions<br/>(100% PII-Scrubbed Payloads Only)"| CF
```

#### Why This Bridge Works Cleanly for a Multi-Day Sprint & Grant Demo
1. **Zero PII Leaves Localhost:** Resume parsing, PII scrubbing, MinIO encrypted storage, and `core_identity` live strictly on your local Linux host. Only scrubbed technical Q&A turns (`CAND-7F3A`) cross the encrypted `cloudflared` tunnel to Colab.
2. **Embeddings Stay 100% Local:** Running `Qwen3-Embedding-0.6B` (or `BAAI/bge-m3` quantized ONNX) locally on CPU takes `< 45ms` per JD/resume and ~1.1 GB RAM—so recruiter search and resume uploads keep working even when Colab is disconnected.
3. **45-Second Stateless Colab Recovery:** Because trained LoRA adapters (`~80–150 MB` each) are pushed to a private Hugging Face repo during training, spinning up a fresh Colab GPU tab takes one cell (`pip install vllm` + download adapters + launch `vllm serve` + `cloudflared tunnel`).
4. **Hardware Sizing per Colab Tier:**
   - **Colab Free / Pro `T4 (15 GB VRAM)`:** Serve `Qwen/Qwen3-4B` (or `Qwen3-8B-AWQ` with `--gpu-memory-utilization 0.90 --max-model-len 4096 --enable-lora --max-loras 3`).
   - **Colab Pro `L4 (24 GB VRAM)` / `A100 (40 GB)`:** Serve `Qwen/Qwen3-8B` in FP8/BF16 or 4-bit with `--max-model-len 8192 --enable-lora --max-loras 3 --max-lora-rank 32 --guided-decoding-backend xgrammar`.
5. **Local Offline Failover:** Unsloth exports the exact same checkpoints to **GGUF (`Q4_K_M`)**. A circuit breaker in FastAPI (`InferenceRouter`) falls back to local `llama.cpp` / `Ollama` if the Colab tunnel returns `502/timeout`, guaranteeing an unbreakable live demo.

### 8.2 Topology B: Dedicated Cloud Production (Post-Grant v1)

- **Kubernetes / Single-Node GPU Host (`1x NVIDIA L4 24GB` or `A10G 24GB`):** Co-hosts `vLLM` (`Qwen3-8B` + 3 hot-swappable LoRAs, handling ~25–40 concurrent interviews via continuous batching and PagedAttention).
- **Stateless App Tier:** Go Core (`2+` replicas) + FastAPI Interview API (`2+` replicas) + Python Grading Workers autoscaled on Redis Stream lag (`XINFO GROUPS`).
- **Managed Data Tier:** Cloud PostgreSQL + `pgvector`, Redis Sentinel/Cluster, S3 with KMS SSE-KMS and enforced 90-day lifecycle rules.

---

## 9. Recommended Monorepo Directory Blueprint

```text
unseen-talent/
├── ARCHITECTURE.md                  # This master system architecture specification
├── TRAINING_AND_BIAS_SPEC.md        # Unsloth SFT + GRPO + Automated Bias Gate specification
├── FRONTEND_SPEC.md                 # Frontend architecture, routes, TS contracts & teammate guide
├── deploy/
│   ├── docker-compose.yml           # Postgres+pgvector, Redis, MinIO, Go Core, FastAPI, Caddy
│   ├── Caddyfile                    # Reverse proxy, rate limits, SSE flush rules
│   └── colab/
│       └── vllm_multilora_bridge.ipynb  # 1-click Colab vLLM + cloudflared serving node
├── config/
│   └── settings.yaml                # Typed runtime config (DB roles, vLLM URL, fallback GGUF)
├── services/
│   ├── core-go/                     # Golang Core Hiring & Deterministic Ranking Service
│   │   ├── cmd/server/main.go
│   │   ├── migrations/              # Sole DDL source of truth (core_identity + blind_assessment)
│   │   └── internal/
│   │       ├── auth/                # JWT RBAC + Argon2id
│   │       ├── vault/               # AES-256-GCM PII Vault + Audited Reveal Controller
│   │       ├── vacancy/             # JD & Rubric Weight CRUD
│   │       └── ranker/              # Two-stage SQL + pgvector HNSW Hybrid Ranker
│   └── ai-python/                   # Python FastAPI Orchestration, Scrubber & Grading Workers
│       ├── app/
│       │   ├── main.py
│       │   ├── config.py            # Typed Pydantic config loader
│       │   ├── scrubber/            # Regex + University Gazetteer + GLiNER + Quarantine Gate
│       │   ├── interview/           # 5-8 Turn Deterministic State Machine
│       │   ├── mcp_server/          # In-process context tools + Streamable HTTP MCP endpoint
│       │   ├── inference/           # vLLM Multi-LoRA client + xgrammar schemas + GGUF failover
│       │   ├── embeddings/          # Local CPU/ONNX Qwen3-Embedding-0.6B / bge-m3 wrapper
│       │   └── workers/             # Redis Streams consumer (grader-lora -> quote check -> coach-lora)
│       └── tests/
│           └── test_scrubber_zero_leak.py
├── mlops/                           # Offline Custom Model Training & Bias-Audit Pipeline
│   ├── datasets/                    # Synthetic & mentor-calibrated dataset builders + rubrics
│   ├── sft/                         # Unsloth 4-bit QLoRA SFT scripts (interviewer, grader, coach)
│   ├── grpo/                        # Unsloth GRPO reward functions & trainer for grader-lora
│   └── eval_gate/                   # Tier-1 vs Tier-3 A/B parity, variance (<=5%), Spearman check
└── web/                             # TypeScript + React (Candidate Portal & Recruiter Dashboard)
    ├── src/features/candidate/
    └── src/features/recruiter/
```
