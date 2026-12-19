# Unseen Talent — Frontend Architecture & Teammate Implementation Guide

> **Companion Specs:** [ARCHITECTURE.md](file:///home/cipher/unseen%20talent/ARCHITECTURE.md) | [TRAINING_AND_BIAS_SPEC.md](file:///home/cipher/unseen%20talent/TRAINING_AND_BIAS_SPEC.md)  
> **Target Audience:** Frontend Engineering Teammate (`web/` — TypeScript + React)  
> **Goal:** Enable parallel, zero-blocker UI development with exact route maps, UX state machines, TypeScript API contracts, SSE + offline resilience patterns, and Mock Service Worker (MSW) fixtures before backend services are deployed.

---

## 1. Core UX Pillars (Read First)

Unseen Talent is **not** a generic chat wrapper or keyword job board. Every UI screen enforces four product guarantees:

1. **Tier-2/3 Network & Device Resilience:**  
   Candidates in Tier-2/3 cities frequently test on mid-range laptops or unstable mobile hotspots. The assessment room must keep initial JS `< 150 KB` gzipped, buffer every keystroke locally (`IndexedDB` / `localStorage`), debounce-sync drafts to Redis, and recover cleanly from mid-turn disconnects without losing a single character.
2. **Blind-by-Default Identity Isolation:**  
   Recruiter views **never** render candidate names, emails, avatars, genders, locations, or college names during screening. Candidates appear strictly by opaque handles (e.g., `CAND-7F3A9C`) until _both_ recruiter shortlisting and candidate consent transition `shortlist.status` to `REVEALED`.
3. **Evidence-First Explainability (No Black-Box AI Scores):**  
   Every rubric score (`0–3` across 4 dimensions) displayed to a candidate or recruiter must visually link to the exact **verbatim `cited_evidence_quote`** highlighted inside the blind transcript turn where it occurred.
4. **Non-Intrusive Integrity Telemetry:**  
   **No webcam or microphone proctoring** (which breaks on low-bandwidth devices and harms accessibility). Instead, the interview composer passively records turn latency (`response_latency_ms`), paste character ratio (`paste_char_ratio`), and window blur counts (`tab_blur_count`).

---

## 2. Recommended Frontend Stack & Directory Structure

| Concern                  | Choice                                                        | Why                                                                                                                                                                  |
| :----------------------- | :------------------------------------------------------------ | :------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Build & Core**         | **Vite 6 + React 19 + TypeScript (strict)**                   | Fast HMR, zero SSR complexity needed behind authenticated portals, clean tree-shaking.                                                                               |
| **Styling & Primitives** | **TailwindCSS v4 + Native HTML `<dialog>` / ARIA primitives** | Use native `<dialog>` (`showModal()`) for focus-trapped confirmation modals (Final Submit, PII Reveal Consent) and accessible keyboard-navigable controls.           |
| **Routing & Guards**     | **React Router v7** (or **TanStack Router**)                  | Enforces strict role-scoped layouts (`CANDIDATE` vs. `RECRUITER` JWT claims).                                                                                        |
| **Server State & SSE**   | **TanStack Query v5 + `@microsoft/fetch-event-source`**       | `@microsoft/fetch-event-source` supports sending `Authorization: Bearer <jwt>` headers on SSE connections (native `EventSource` does not) plus custom retry backoff. |
| **Local Draft Buffer**   | **Zustand (`persist` middleware)**                            | Instant local keystroke persistence keyed by `sessionId + turnIndex` so refreshes never wipe an answer.                                                              |
| **Forms & Validation**   | **React Hook Form + `zod`**                                   | Enforces rubric weight normalization ($\sum w_k = 1.00$) and file upload constraints client-side.                                                                    |
| **Parallel Mocking**     | **MSW (Mock Service Worker v2)**                              | Lets you build and demo 100% of Candidate & Recruiter flows immediately against typed mock handlers.                                                                 |

### `web/` Folder Blueprint

```text
web/
├── index.html
├── package.json
├── vite.config.ts                   # Proxies /api/v1 -> http://localhost:80 (Caddy Gateway)
└── src/
    ├── main.tsx                     # Boots MSW in dev when VITE_ENABLE_MSW=true
    ├── app/
    │   ├── router.tsx               # Public, Candidate, and Recruiter route trees
    │   ├── providers.tsx            # QueryClientProvider, AuthProvider, ToastProvider
    │   └── RoleGuard.tsx            # Redirects unauthorized JWT scopes
    ├── types/
    │   └── api.ts                   # Canonical TypeScript contracts (Section 6 below)
    ├── lib/
    │   ├── apiClient.ts             # Fetch/ky wrapper with JWT refresh & error normalization
    │   ├── sseClient.ts             # SSE subscription + automatic 4s polling fallback
    │   └── formatters.ts            # Score % formatters, relative timestamps
    ├── hooks/
    │   ├── useTurnTelemetry.ts      # Captures latency, paste ratio & tab blurs cleanly
    │   └── useOfflineDraftSync.ts   # Syncs Zustand local draft <-> Redis auto-save endpoint
    ├── mocks/                       # MSW handlers & realistic Tier-1/3 blind transcript fixtures
    │   ├── browser.ts
    │   ├── fixtures.ts
    │   └── handlers.ts
    ├── components/
    │   ├── ui/                      # ConfirmDialog (<dialog>), Badge, ScoreBar, ConnectionPill
    │   └── transcript/              # EvidenceQuoteCard, TranscriptTurnList (shared by both portals)
    └── features/
        ├── auth/                    # Login, Register (with explicit privacy/90d-TTL consent)
        ├── candidate/
        │   ├── ResumeOnboardingPage.tsx
        │   ├── BlindProfilePreviewCard.tsx
        │   ├── InterviewRoomPage.tsx
        │   ├── GradingWaitingRoomPage.tsx
        │   ├── ScorecardAndCoachPage.tsx
        │   ├── InvitesAndConsentPage.tsx
        │   └── JdMockPrepPage.tsx
        └── recruiter/
            ├── CompanySetupPage.tsx
            ├── VacancyBuilderPage.tsx
            ├── RubricWeightSliders.tsx
            ├── RankedShortlistPage.tsx
            ├── CandidateEvidenceDrawer.tsx
            └── AuditedRevealDialog.tsx
```

---

## 3. End-to-End User Flows & Route Map

```mermaid
flowchart LR
    subgraph AUTH["Public & Auth"]
        L["/login & /register<br/>Role: Candidate | Recruiter"]
    end

    subgraph CAND["Candidate Portal (/candidate/*)"]
        C1["1. /candidate/onboarding<br/>Upload PDF -> Inspect Blinded Profile<br/>Confirm Track (Backend/Frontend/Data/QA)"]
        C2["2. /candidate/assessment/:sessionId<br/>Distraction-Free 5–8 Turn Adaptive Q&A<br/>(Local + Redis Auto-Save, Telemetry)"]
        C3["3. /candidate/assessment/:sessionId/grading<br/>Live SSE Grading Progress<br/>(Polling Fallback on Slow Networks)"]
        C4["4. /candidate/report/:sessionId<br/>4D Verified Scorecard + Cited Quotes<br/>+ 7-Day Learning Plan & Rejection Risks"]
        C5["5. /candidate/invites<br/>Shortlist Notifications -> Mutual PII Consent<br/>& Unlocked JD-Specific Mock Prep"]
        C1 --> C2 --> C3 --> C4 --> C5
    end

    subgraph REC["Recruiter Dashboard (/recruiter/*)"]
        R1["1. /recruiter/company<br/>Company Profile & Verification"]
        R2["2. /recruiter/vacancies/new<br/>Must-Have vs Nice-to-Have Skills<br/>+ 4D Rubric Weights + Alpha Slider"]
        R3["3. /recruiter/vacancies/:id/rankings<br/>Blind Ranked Table (CAND-XXXX)<br/>Match % Breakdown + Filters"]
        R4["4. Evidence Slide-Over Drawer<br/>4D Scores + Highlighted Transcript Quotes<br/>-> Shortlist & Unlock JD Prep"]
        R5["5. Mutual Reveal Unlocked<br/>Audited Contact Info View"]
        R1 --> R2 --> R3 --> R4 --> R5
    end

    L -->|role = CANDIDATE| C1
    L -->|role = RECRUITER| R1
    R4 -.->|Notifies & Unlocks JD Prep| C5
    C5 -.->|Candidate Consents to Reveal| R5
```

---

## 4. Screen-by-Screen Functional Specifications

### 4.1 Candidate Portal Screens

#### A. `/candidate/onboarding` — Resume Upload & "Trust Proof" Blind Preview

- **Upload Zone:** Accepts `.pdf` (`<= 5 MB`). Displays explicit privacy guarantee: _"Raw PDF is encrypted and auto-deleted in 90 days. Colleges, names, locations, and GPAs are stripped before AI or recruiters ever see your profile."_
- **3-Step Processing Stepper:** `Extracting Text` → `Scrubbing PII & College Pedigree` → `Vectorizing Technical Claims`.
- **Blind Profile Verification Card (Crucial UX Differentiator):** Immediately renders the returned `blinded_claims_json` alongside their assigned `public_handle` (e.g., `CAND-7F3A9C`) so the candidate can **see with their own eyes** that `[INSTITUTION_REDACTED]` replaced their college name while preserving their projects and skills.
- **CTA:** Select/confirm `primary_track` (`BACKEND`, `FRONTEND`, `DATA`, `QA`, `DEVOPS`) → **"Start Adaptive Technical Assessment"** (`POST /api/v1/assessments/start`).

#### B. `/candidate/assessment/:sessionId` — Distraction-Free Adaptive Interview Room

- **Header Bar (Minimalist):**
  - Left: Handle badge (`CAND-7F3A9C`) + Role Track badge (`BACKEND`).
  - Center: Adaptive step indicator (`Turn 3 • 5–8 Adaptive Questions` — note: do **not** show a misleading percentage bar that jumps backwards if the state machine extends from 6 to 8 turns; show filled dots for completed turns and dashed dots for `5..8`).
  - Right: **`ConnectionPill`** (`Saved to cloud` | `Saving...` | `Offline — saved on device`).
- **Conversation Workspace:**
  - **Prior Turns Accordion:** Completed Q&A turns collapse into compact read-only cards so the screen stays uncluttered, expandable anytime if the candidate needs to reference an earlier design choice (especially on Turn 6 `CONSISTENCY_CHECK`).
  - **Active Question Card:** Clean typography supporting inline code and multi-line code/log blocks (render markdown code fences safely without allowing raw HTML injection).
  - **Answer Composer:**
    - Auto-expanding `<textarea>` + toggleable monospace code-snippet block helper.
    - Word/character counter (minimum 20 chars required to submit; warns gently if submitting `< 60` chars on a deep debugging question).
    - Plain-language tip banner: _"Write naturally—broken English or Hinglish phrasing is never penalized. Focus on concrete debugging steps, mechanisms, and trade-offs."_
    - Submit button opens a lightweight native `<dialog>` confirmation only if `current_turn >= 5` or on explicit finish, preventing accidental `Enter` submissions.

#### C. `/candidate/assessment/:sessionId/grading` — Async SSE Waiting Room

- Triggered immediately when `POST /api/v1/assessments/:id/turn` returns `202 Accepted` (`status: "GRADING_QUEUED"`).
- Opens SSE stream `GET /api/v1/assessments/:id/events` and animates four real pipeline stages:
  1. `GRADING_QUEUED` — _Transcript sealed & queued..._
  2. `SCORING_RUBRIC` — _Evaluating 4 engineering dimensions & verifying transcript quotes..._
  3. `GENERATING_COACH_PLAN` — _Building your personalized gap analysis & 7-day learning plan..._
  4. `COMPLETED` — Auto-navigates to `/candidate/report/:sessionId`.
- **Mandatory Resilience Fallback:** If SSE disconnects or fails to receive an event for `> 5s`, automatically fall back to polling `GET /api/v1/assessments/:id/status` every `4s`.

#### D. `/candidate/report/:sessionId` — Verified Scorecard & 7-Day Coaching Plan

- **Top Summary Band:** Canonical Total (`e.g., 9 / 12`), 4-Dimension visual score cards (`0–3` scale with labels: `0 = Unverified`, `1 = Surface`, `2 = Applied`, `3 = Production-Ready`), and Verified Skill Tags (`PostgreSQL 2.8/3.0`, `Concurrency 2.5/3.0`).
- **Evidence Tabs:** Clicking any of the 4 dimensions scrolls/highlights the exact `cited_evidence_quote` inside the candidate's own Turn `N` answer alongside `technical_justification`.
- **Actionable Coaching Roadmap (`coach-lora`):**
  - **Rejection Risks Callout:** Direct, constructive explanation of _why_ a hiring manager might reject them today (`rejection_risk_if_unfixed`).
  - **7-Day Practice Checklist:** Concrete tasks with `estimated_hours` (`1–12h`) and interactive local completion checkboxes.
  - **Mock Follow-Up Drills:** 2–3 targeted practice prompts addressing their weakest rubric dimension.

#### E. `/candidate/invites` & `/candidate/prep/:vacancyId` — Shortlists, Consent & JD Prep

- Lists recruiter shortlist invites showing Company Name, Vacancy Title, Match Score %, and whether **JD-Specific Mock Prep** is unlocked (`jd_prep_unlocked === true`).
- **"Reveal My Identity" Flow:** Clicking _Accept Interview Invite_ opens a native `<dialog>` modal detailing the exact PII fields (`Full Name`, `Email`, `Phone`) that will be unlocked **only** to that company and logged in `reveal_audit_log`.

---

### 4.2 Recruiter Dashboard Screens

#### A. `/recruiter/vacancies/new` — Vacancy & Interactive Rubric Weight Builder

- **Basic Details:** Title, Role Track (`BACKEND | FRONTEND | DATA | QA | DEVOPS`), Blind JD Summary (technical problem & stack description).
- **Skill Gates:**
  - `must_have_skills` (Multi-select autocomplete from canonical `skill_taxonomy` — acts as a hard SQL filter).
  - `nice_to_have_skills` (Capped `+5%` tie-breaker bonus).
- **4-Dimension Rubric Weight Sliders (`RubricWeightSliders.tsx`):**
  - Four linked percentage sliders (`Fundamentals`, `Problem Solving & Debugging`, `System Trade-offs`, `Logic Clarity`) that **always normalize/validate to `100%` (`1.00`)**, with 1-click role presets (e.g., _Systems Backend Preset: 30% / 35% / 20% / 15%_).
- **Hybrid Ranking Balance ($\alpha$) & Cutoff:**
  - Slider for `alpha_rubric_weight` (`0.40` to `0.90`, default `0.65`): visually explains _"65% Verified Assessment Score + 35% Project/JD Semantic Vector Match"_.
  - Minimum canonical score gate (`min_verified_total`, default `6.0 / 12.0`).

#### B. `/recruiter/vacancies/:vacancyId/rankings` — Blind Ranked Shortlist Table

- **Responsive Data Table** (semantic `<table>` with sticky header, horizontal scroll container on small viewports, keyboard-accessible row inspection):
  - **Rank (`#1`, `#2`, ...)**
  - **Candidate Handle:** Monospace chip `CAND-7F3A9C` (replaced by revealed name chip _only_ when `status === 'REVEALED'`).
  - **Final Match %:** Prominent score (e.g., `88.4%`) with a dual-tone micro progress bar decomposing `Rubric Contribution` vs. `Semantic Vector Similarity`.
  - **Canonical Rubric (`0–12`):** Four compact mini-bars (`F:3 | PS:3 | ST:2 | LC:2 → 10/12`).
  - **Verified Skills Match:** Green chips for verified `must_have_skills`.
  - **Integrity Signal:** `CLEAN` (subtle neutral/green check) or `REVIEW` (amber badge prompting recruiter to check Turn 6 consistency in the drawer; `FLAGGED_HIGH` is already excluded by Go Core).
  - **Status & Action:** `Inspect Evidence` | `Shortlist & Unlock JD Prep` | `Invited (Awaiting Consent)` | `View Contact`.

#### C. `CandidateEvidenceDrawer.tsx` — Side-by-Side Transcript & Quote Proof

- Opens as an accessible slide-over panel when clicking a candidate row:
  - **Tab 1 — Dimension Evidence:** Displays all 4 rubric dimensions (`0–3`), the model's `technical_justification`, and the verbatim `cited_evidence_quote` with a _"Jump to Turn #4 in Transcript"_ link.
  - **Tab 2 — Full Blind Transcript:** Complete 5–8 turn Q&A with highlighted cited spans and per-turn response latency badges.
  - **Tab 3 — Blind Project Claims:** Scrubbed resume project/skill claims (`blinded_claims_json`).
  - **Footer CTA:** **"Shortlist Candidate"** (`POST /api/v1/vacancies/:id/shortlist/:candidateId`, checkbox `unlock_jd_prep: true` checked by default).

---

## 5. Critical Client Engineering Mechanics

### 5.1 Non-Intrusive Anti-Cheat Telemetry Hook (`useTurnTelemetry.ts`)

Attach these handlers strictly to the active turn composer—never request clipboard read permissions (`navigator.clipboard.readText()` triggers scary browser permission prompts; standard React `onPaste` `e.clipboardData.getData('text')` requires **zero** permissions!):

````ts
import { useCallback, useEffect, useRef } from "react";

export interface TurnTelemetrySnapshot {
  response_latency_ms: number;
  paste_char_ratio: number;
  paste_event_count: number;
  tab_blur_count: number;
}

export function useTurnTelemetry(turnIndex: number, currentAnswer: string) {
  const questionRenderedAt = useRef<number>( performance.now() );
  const pastedCharsTotal = useRef<number>(0);
v

---

## 7. Accessibility, Security & Gateway Rules

1. **Vite Dev Proxy Configuration (`vite.config.ts`):**
   Route all `/api/v1` calls through a single relative origin (`/api/v1/...`) so local development matches production Caddy reverse-proxy routing with zero CORS headaches:
   ```ts
   server: {
     port: 5173,
     proxy: {
       "/api/v1/auth": "http://localhost:8080",
       "/api/v1/vacancies": "http://localhost:8080",
       "/api/v1/reveals": "http://localhost:8080",
       "/api/v1/resumes": "http://localhost:8000",
       "/api/v1/assessments": "http://localhost:8000",
       "/api/v1/prep": "http://localhost:8000",
     },
   }
````

2. **XSS & Transcript Sanitization:** Candidate answers and resume claims are untrusted user input. Render plain text or sanitize markdown code blocks strictly—**never** use `dangerouslySetInnerHTML` on raw transcript strings.
3. **Native `<dialog>` Modals, Non-Blocking Evidence Drawer & Responsive Table Primitives:**
   - **Confirmation Modals (`Final Assessment Submit` & `Mutual PII Reveal Consent`):** Use native `<dialog aria-labelledby="...">` opened via `dialogRef.current?.showModal()` with `<form method="dialog">` and `autofocus` on the safe `Cancel` button. Do **not** add redundant `role="dialog"`, `aria-modal`, or `body { overflow: hidden }` scroll locks; instead prevent scroll chaining in global CSS and clear `dialog.returnValue = ""` on `close`:
     ```css
     dialog:modal {
       overscroll-behavior: contain;
     }
     dialog::backdrop {
       overflow: hidden;
       overscroll-behavior: contain;
     }
     ```
   - **Non-Blocking `CandidateEvidenceDrawer`:** Because recruiters compare rows while reading cited quotes, render the slide-over inspector as `<dialog popover="auto" aria-labelledby="...">` (conditionally loading `@oddbird/popover-polyfill` via `if (!Object.hasOwn(HTMLElement.prototype, "popover")) import("@oddbird/popover-polyfill")` for older browsers) with an explicit Close `<button>`.
   - **Responsive Shortlist Table (`RankedShortlistPage`):** Wrap semantic `<table>` (`<caption>`, `<thead>`, `<tbody>`, and `<th scope="row">` for the `CAND-XXXX` handle) inside `<div tabIndex={0} role="region" aria-labelledby="shortlist-caption" className="table-wrapper">` with `container-type: inline-size`, sticky `<thead>` + sticky row `<th>`, and a `@container (width < 640px)` stacked-card fallback injecting column labels via `td::before`. Ensure all score badges pair color with numeric labels (`2/3 Applied`) for WCAG 2.2 AA contrast.

---

## 8. Suggested 4-Phase Sprint Order for the Frontend Teammate

- **Phase 1 — Foundation & Mock Layer (Day 1 Morning):**  
  Initialize `web/` (Vite + React + TS + Tailwind + React Router + TanStack Query), drop in `src/types/api.ts`, and wire **MSW (`src/mocks/handlers.ts`)** with two realistic mock candidates (`CAND-7F3A9C` strong Tier-3 vernacular backend engineer; `CAND-2B19E0` polished buzzword bluff) so UI development never blocks on backend uptime.
- **Phase 2 — Candidate Core Loop (Day 1 Afternoon – Day 2):**  
  Build `ResumeOnboardingPage` (with `BlindProfilePreviewCard`), `InterviewRoomPage` (with `useTurnTelemetry` + `useOfflineDraftSync`), `GradingWaitingRoomPage` (SSE + 4s polling fallback), and `ScorecardAndCoachPage`.
- **Phase 3 — Recruiter Core Loop (Day 2 Afternoon – Day 3):**  
  Build `VacancyBuilderPage` (normalized `RubricWeightSliders` + $\alpha$ slider), `RankedShortlistPage` (hybrid match decomposition bar), and `CandidateEvidenceDrawer` (quote-to-turn jump highlight).
- **Phase 4 — Mutual Reveal Loop & Gateway Integration (Day 3 Afternoon – Day 4):**  
  Build `/candidate/invites` consent `<dialog>`, `/recruiter` unlocked contact badge, and flip `VITE_ENABLE_MSW=false` to test end-to-end against Go Core (`:8080`), FastAPI (`:8000`), and the Colab vLLM Multi-LoRA bridge.
