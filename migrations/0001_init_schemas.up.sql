-- Unseen Talent — Dual-Schema PostgreSQL 16 + pgvector Initialization
-- Sole Migration Owner: Go Core (golang-migrate)
-- Security Invariant: py_ai_rw has ZERO privileges on core_identity schema.

CREATE EXTENSION IF NOT EXISTS vector;

-- 1. Create isolated service roles (idempotent)
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'go_core_rw') THEN
        CREATE ROLE go_core_rw WITH LOGIN PASSWORD 'go_core_dev_pw';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'py_ai_rw') THEN
        CREATE ROLE py_ai_rw WITH LOGIN PASSWORD 'py_ai_dev_pw';
    END IF;
END
$$;

-- 2. core_identity Schema (Go Core Exclusive)
CREATE SCHEMA IF NOT EXISTS core_identity;

CREATE TABLE IF NOT EXISTS core_identity.users (
    id                UUID PRIMARY KEY,
    role              VARCHAR(20) NOT NULL CHECK (role IN ('CANDIDATE', 'RECRUITER', 'ADMIN')),
    email_hmac        BYTEA UNIQUE NOT NULL,
    password_hash     TEXT NOT NULL,
    visibility_opt_in BOOLEAN NOT NULL DEFAULT TRUE,
    training_opt_in   BOOLEAN NOT NULL DEFAULT FALSE,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS core_identity.candidate_pii_vault (
    user_id                UUID PRIMARY KEY REFERENCES core_identity.users(id) ON DELETE CASCADE,
    public_handle          VARCHAR(24) UNIQUE NOT NULL,
    encrypted_full_name    BYTEA NOT NULL,
    encrypted_email        BYTEA NOT NULL,
    encrypted_phone        BYTEA,
    raw_resume_s3_key      TEXT,
    raw_resume_expires_at  TIMESTAMPTZ,
    institution_tier_audit SMALLINT CHECK (institution_tier_audit IN (1, 2, 3)),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS core_identity.companies (
    id          UUID PRIMARY KEY,
    owner_id    UUID NOT NULL REFERENCES core_identity.users(id),
    name        TEXT NOT NULL,
    domain      TEXT,
    verified    BOOLEAN NOT NULL DEFAULT FALSE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS core_identity.reveal_audit_log (
    id              UUID PRIMARY KEY,
    vacancy_id      UUID NOT NULL,
    candidate_id    UUID NOT NULL REFERENCES core_identity.users(id),
    recruiter_id    UUID NOT NULL REFERENCES core_identity.users(id),
    reveal_reason   VARCHAR(40) NOT NULL CHECK (reveal_reason IN ('SHORTLIST_MUTUAL_OPT_IN', 'INTERVIEW_INVITE')),
    revealed_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Hard DB-level PII Isolation
REVOKE ALL ON SCHEMA core_identity FROM PUBLIC, py_ai_rw;
REVOKE ALL ON ALL TABLES IN SCHEMA core_identity FROM PUBLIC, py_ai_rw;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA core_identity FROM PUBLIC, py_ai_rw;

GRANT USAGE, CREATE ON SCHEMA core_identity TO go_core_rw;
GRANT ALL PRIVILEGES ON ALL TABLES IN SCHEMA core_identity TO go_core_rw;
GRANT ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA core_identity TO go_core_rw;
ALTER DEFAULT PRIVILEGES IN SCHEMA core_identity GRANT ALL PRIVILEGES ON TABLES TO go_core_rw;
ALTER DEFAULT PRIVILEGES IN SCHEMA core_identity REVOKE ALL ON TABLES FROM PUBLIC, py_ai_rw;

-- 3. blind_assessment Schema (Controlled Shared Access)
CREATE SCHEMA IF NOT EXISTS blind_assessment;

CREATE TABLE IF NOT EXISTS blind_assessment.blind_profiles (
    candidate_id        UUID PRIMARY KEY,
    public_handle       VARCHAR(24) UNIQUE NOT NULL,
    primary_track       VARCHAR(32) NOT NULL CHECK (primary_track IN ('BACKEND', 'FRONTEND', 'DATA', 'QA', 'DEVOPS')),
    blinded_claims_json JSONB NOT NULL,
    extracted_skills    TEXT[] NOT NULL,
    scrubber_version    VARCHAR(32) NOT NULL,
    embedding_version   VARCHAR(48) NOT NULL,
    skill_embedding     vector(384) NOT NULL,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_blind_profiles_embedding
    ON blind_assessment.blind_profiles
    USING hnsw (skill_embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 128);

CREATE TABLE IF NOT EXISTS blind_assessment.vacancies (
    id                  UUID PRIMARY KEY,
    company_id          UUID NOT NULL,
    title               TEXT NOT NULL,
    role_track          VARCHAR(32) NOT NULL CHECK (role_track IN ('BACKEND', 'FRONTEND', 'DATA', 'QA', 'DEVOPS')),
    must_have_skills    TEXT[] NOT NULL DEFAULT '{}',
    nice_to_have_skills TEXT[] NOT NULL DEFAULT '{}',
    min_verified_total  NUMERIC(4,2) NOT NULL DEFAULT 6.00,
    rubric_weights_json JSONB NOT NULL,
    alpha_rubric_weight NUMERIC(3,2) NOT NULL DEFAULT 0.65 CHECK (alpha_rubric_weight BETWEEN 0.40 AND 0.90),
    blind_jd_summary    TEXT NOT NULL,
    embedding_version   VARCHAR(48) NOT NULL,
    jd_embedding        vector(384) NOT NULL,
    status              VARCHAR(20) NOT NULL DEFAULT 'OPEN',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_vacancies_embedding
    ON blind_assessment.vacancies
    USING hnsw (jd_embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 128);

CREATE TABLE IF NOT EXISTS blind_assessment.assessment_sessions (
    id                  UUID PRIMARY KEY,
    candidate_id        UUID NOT NULL REFERENCES blind_assessment.blind_profiles(candidate_id) ON DELETE CASCADE,
    role_track          VARCHAR(32) NOT NULL CHECK (role_track IN ('BACKEND', 'FRONTEND', 'DATA', 'QA', 'DEVOPS')),
    rubric_version      VARCHAR(32) NOT NULL,
    status              VARCHAR(24) NOT NULL CHECK (status IN ('IN_PROGRESS', 'GRADING_QUEUED', 'COMPLETED', 'FAILED', 'EXPIRED')),
    current_turn        SMALLINT NOT NULL DEFAULT 0,
    max_turns           SMALLINT NOT NULL DEFAULT 8,
    cheat_signals_json  JSONB NOT NULL DEFAULT '{}'::jsonb,
    integrity_tier      VARCHAR(16) NOT NULL DEFAULT 'CLEAN' CHECK (integrity_tier IN ('CLEAN', 'REVIEW', 'FLAGGED_HIGH')),
    started_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at        TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS blind_assessment.assessment_turns (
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

CREATE TABLE IF NOT EXISTS blind_assessment.scorecards (
    id                      UUID PRIMARY KEY,
    session_id              UUID UNIQUE NOT NULL REFERENCES blind_assessment.assessment_sessions(id) ON DELETE CASCADE,
    candidate_id            UUID NOT NULL REFERENCES blind_assessment.blind_profiles(candidate_id) ON DELETE CASCADE,
    role_track              VARCHAR(32) NOT NULL,
    score_fundamentals      SMALLINT NOT NULL CHECK (score_fundamentals BETWEEN 0 AND 3),
    score_problem_solving   SMALLINT NOT NULL CHECK (score_problem_solving BETWEEN 0 AND 3),
    score_system_tradeoffs  SMALLINT NOT NULL CHECK (score_system_tradeoffs BETWEEN 0 AND 3),
    score_logic_clarity     SMALLINT NOT NULL CHECK (score_logic_clarity BETWEEN 0 AND 3),
    canonical_total         SMALLINT GENERATED ALWAYS AS (
        score_fundamentals + score_problem_solving + score_system_tradeoffs + score_logic_clarity
    ) STORED,
    evidence_citations_json JSONB NOT NULL,
    verified_skills_json    JSONB NOT NULL,
    strengths_json          JSONB NOT NULL,
    rejection_risks_json    JSONB NOT NULL,
    learning_plan_json      JSONB NOT NULL,
    grader_adapter_version  VARCHAR(64) NOT NULL,
    coach_adapter_version   VARCHAR(64) NOT NULL,
    rubric_hash             CHAR(64) NOT NULL,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS blind_assessment.shortlists (
    vacancy_id           UUID NOT NULL REFERENCES blind_assessment.vacancies(id) ON DELETE CASCADE,
    candidate_id         UUID NOT NULL REFERENCES blind_assessment.blind_profiles(candidate_id) ON DELETE CASCADE,
    scorecard_id         UUID NOT NULL REFERENCES blind_assessment.scorecards(id) ON DELETE CASCADE,
    weighted_rubric_norm NUMERIC(5,4) NOT NULL,
    vector_similarity    NUMERIC(5,4) NOT NULL,
    final_match_score    NUMERIC(5,4) NOT NULL,
    status               VARCHAR(24) NOT NULL DEFAULT 'RANKED' CHECK (status IN ('RANKED', 'SHORTLISTED', 'CANDIDATE_ACCEPTED', 'REVEALED', 'REJECTED')),
    jd_prep_unlocked     BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (vacancy_id, candidate_id)
);

-- Controlled Grants for blind_assessment
GRANT USAGE, CREATE ON SCHEMA blind_assessment TO go_core_rw;
GRANT ALL PRIVILEGES ON ALL TABLES IN SCHEMA blind_assessment TO go_core_rw;
GRANT ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA blind_assessment TO go_core_rw;

GRANT USAGE ON SCHEMA blind_assessment TO py_ai_rw;
GRANT SELECT, INSERT, UPDATE, DELETE ON
    blind_assessment.blind_profiles,
    blind_assessment.assessment_sessions,
    blind_assessment.assessment_turns,
    blind_assessment.scorecards
    TO py_ai_rw;
GRANT SELECT ON
    blind_assessment.vacancies,
    blind_assessment.shortlists
    TO py_ai_rw;
