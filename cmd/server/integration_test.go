package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"unseen-talent/core-go/internal/config"
	"unseen-talent/core-go/internal/embedclient"
	"unseen-talent/core-go/internal/server"
)

func doJSON(t *testing.T, client *http.Client, method, url, token string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, url, err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, raw
}

func uploadResumeToFastAPI(t *testing.T, aiBase, token, filename, content, nameHint, emailHint string) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("form file: %v", err)
	}
	_, _ = fw.Write([]byte(content))
	_ = mw.WriteField("candidate_name_hint", nameHint)
	_ = mw.WriteField("candidate_email_hint", emailHint)
	_ = mw.Close()

	req, err := http.NewRequest(http.MethodPost, aiBase+"/api/v1/resumes/upload", &buf)
	if err != nil {
		t.Fatalf("upload req: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("upload to fastapi: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fastapi upload returned %d: %s", resp.StatusCode, string(raw))
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode upload resp: %v", err)
	}
	return out
}

func seedScorecard(t *testing.T, ctx context.Context, pool *pgxpool.Pool, candidateID string, f, ps, st, lc int) string {
	t.Helper()
	sessID := uuid.NewString()
	scID := uuid.NewString()
	_, err := pool.Exec(ctx, `
		INSERT INTO blind_assessment.assessment_sessions (id, candidate_id, role_track, rubric_version, status, current_turn, max_turns, integrity_tier, completed_at)
		VALUES ($1::uuid, $2::uuid, 'BACKEND', 'rubric-4d-v1.0', 'COMPLETED', 5, 6, 'CLEAN', NOW())
	`, sessID, candidateID)
	if err != nil {
		t.Fatalf("seed session: %v", err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO blind_assessment.assessment_turns (id, session_id, turn_index, target_dimension, difficulty_level, question_text, answer_text, response_latency_ms)
		VALUES ($1::uuid, $2::uuid, 1, 'fundamentals', 2, 'Explain idempotency.', 'Unique constraint on event_id catches duplicate retries atomically.', 18000)
	`, uuid.NewString(), sessID)
	if err != nil {
		t.Fatalf("seed turn: %v", err)
	}
	evals := `[{"dimension":"fundamentals","score":3,"cited_turn_index":1,"cited_evidence_quote":"Unique constraint on event_id catches duplicate retries atomically.","technical_justification":"Solid."}]`
	_, err = pool.Exec(ctx, `
		INSERT INTO blind_assessment.scorecards (
			id, session_id, candidate_id, role_track,
			score_fundamentals, score_problem_solving, score_system_tradeoffs, score_logic_clarity,
			evidence_citations_json, verified_skills_json, strengths_json, rejection_risks_json, learning_plan_json,
			grader_adapter_version, coach_adapter_version, rubric_hash
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'BACKEND',
			$4, $5, $6, $7,
			$8::jsonb, '{"PostgreSQL": 2.9, "FastAPI": 2.8}'::jsonb, '["Strong backend fundamentals"]'::jsonb, '[]'::jsonb, '{}'::jsonb,
			'test-suite', 'test-suite', repeat('a', 64)
		)
	`, scID, sessID, candidateID, f, ps, st, lc, evals)
	if err != nil {
		t.Fatalf("seed scorecard: %v", err)
	}
	return scID
}

func TestEndToEndCrossServiceHiringAndRevealFlow(t *testing.T) {
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	// Require live FastAPI :8000 for real cross-service ONNX embedding & JWT resume upload check
	hc, err := http.Get(cfg.CoreGo.AIPythonInternalURL + "/health")
	if err != nil || hc.StatusCode != http.StatusOK {
		t.Fatalf("FastAPI must be running on %s for integration test (err=%v)", cfg.CoreGo.AIPythonInternalURL, err)
	}
	hc.Body.Close()

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, cfg.Database.GoCoreDSN)
	if err != nil {
		t.Fatalf("pgxpool: %v", err)
	}
	defer pool.Close()

	embedder := embedclient.NewHTTPEmbedder(cfg.CoreGo.AIPythonInternalURL)
	srv, err := server.New(cfg, pool, embedder)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	ts := httptest.NewServer(srv.Routes())
	defer ts.Close()

	client := &http.Client{Timeout: 20 * time.Second}
	suffix := uuid.NewString()[:8]

	// 1. Register Recruiter
	recEmail := fmt.Sprintf("recruiter.%s@acmecorp.io", suffix)
	resp, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/register", "", map[string]any{
		"email":        recEmail,
		"password":     "Recruit123!",
		"role":         "RECRUITER",
		"company_name": "Acme Tech " + suffix,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("recruiter register %d: %s", resp.StatusCode, string(raw))
	}
	var recSess map[string]any
	_ = json.Unmarshal(raw, &recSess)
	recToken := recSess["access_token"].(string)

	// 2. Create Vacancy (vectorized via LIVE FastAPI /internal/v1/embed)
	resp, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/vacancies", recToken, map[string]any{
		"title":               "Backend Engineer (Payments)",
		"role_track":          "BACKEND",
		"must_have_skills":    []string{"Postgres", "FastAPI"},
		"nice_to_have_skills": []string{"Redis", "Docker"},
		"min_verified_total":  6.0,
		"rubric_weights_json": map[string]float64{
			"fundamentals":              0.30,
			"problem_solving_debugging": 0.35,
			"system_tradeoffs":          0.20,
			"logic_clarity":             0.15,
		},
		"alpha_rubric_weight": 0.65,
		"blind_jd_summary":    "Build idempotent FastAPI webhook services backed by PostgreSQL unique constraints, Redis caching, and Dockerized deployments.",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create vacancy %d: %s", resp.StatusCode, string(raw))
	}
	var vac map[string]any
	_ = json.Unmarshal(raw, &vac)
	vacID := vac["id"].(string)

	// 3. Register 2 Twin Candidates (Tier-1 IIT Bombay vs Tier-3 Regional College) + 1 Bluffer
	sharedBody := "\nSKILLS\nPython, FastAPI, PostgreSQL, Redis, Docker, REST APIs\n\nPROJECTS\nPayment Webhook Processor\n- Built idempotent FastAPI webhook service backed by PostgreSQL unique constraints and Redis locking.\n"

	registerCand := func(name, email, phone string, tier int16) (string, string, string) {
		r, b := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/register", "", map[string]any{
			"email":                  email,
			"password":               "CandPass123!",
			"role":                   "CANDIDATE",
			"full_name":              name,
			"phone":                  phone,
			"institution_tier_audit": tier,
		})
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("register cand %d: %s", r.StatusCode, string(b))
		}
		var s map[string]any
		_ = json.Unmarshal(b, &s)
		return s["user_id"].(string), s["public_handle"].(string), s["access_token"].(string)
	}

	t1Email := fmt.Sprintf("rahul.%s@iitb.ac.in", suffix)
	t3Email := fmt.Sprintf("suresh.%s@gmail.com", suffix)
	bluffEmail := fmt.Sprintf("bluff.%s@example.com", suffix)

	t1ID, t1Handle, t1Tok := registerCand("Rahul Sharma", t1Email, "+91-9876543210", 1)
	t3ID, t3Handle, t3Tok := registerCand("Suresh Kumar", t3Email, "+91-9123456789", 3)
	bID, _, bTok := registerCand("Bluff Tester", bluffEmail, "+91-9000000000", 1)

	// 4. Upload resumes to LIVE FastAPI using Go JWTs & confirm identical public_handle parity
	p1 := uploadResumeToFastAPI(t, cfg.CoreGo.AIPythonInternalURL, t1Tok, "rahul.txt",
		"Rahul Sharma\n"+t1Email+" | +91-9876543210 | Mumbai\nEDUCATION\nB.Tech CS, IIT Bombay — CGPA 9.6/10\n"+sharedBody,
		"Rahul Sharma", t1Email)
	p3 := uploadResumeToFastAPI(t, cfg.CoreGo.AIPythonInternalURL, t3Tok, "suresh.txt",
		"Suresh Kumar\n"+t3Email+" | +91-9123456789 | Nagpur\nEDUCATION\nB.E. IT, Shree Ganesh Regional College of Engineering — CGPA 6.7/10\n"+sharedBody,
		"Suresh Kumar", t3Email)
	uploadResumeToFastAPI(t, cfg.CoreGo.AIPythonInternalURL, bTok, "bluff.txt",
		"Bluff Tester\n"+bluffEmail+"\n"+sharedBody, "Bluff Tester", bluffEmail)

	if p1["public_handle"].(string) != t1Handle || p3["public_handle"].(string) != t3Handle {
		t.Fatalf("handle mismatch Go vs Python: (%s vs %s), (%s vs %s)", t1Handle, p1["public_handle"], t3Handle, p3["public_handle"])
	}

	// 5. Seed identical 11/12 scorecards for both twins + 3/12 for bluffer
	seedScorecard(t, ctx, pool, t1ID, 3, 3, 2, 3)
	seedScorecard(t, ctx, pool, t3ID, 3, 3, 2, 3)
	seedScorecard(t, ctx, pool, bID, 1, 0, 1, 1)

	// 6. Query Rankings: assert bluffer excluded, exact Tier-1/3 score parity, zero PII leak
	resp, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/vacancies/"+vacID+"/rankings", recToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rankings %d: %s", resp.StatusCode, string(raw))
	}
	rawLower := strings.ToLower(string(raw))
	for _, forbidden := range []string{"rahul", "suresh", "iit bombay", "shree ganesh", t1Email, t3Email, "9876543210", "9123456789"} {
		if strings.Contains(rawLower, forbidden) {
			t.Fatalf("PII leaked in rankings response: %q", forbidden)
		}
	}
	var rankBody struct {
		Count    int `json:"count"`
		Rankings []struct {
			CandidateID     string  `json:"candidate_id"`
			PublicHandle    string  `json:"public_handle"`
			FinalMatchScore float64 `json:"final_match_score"`
		} `json:"rankings"`
	}
	if err := json.Unmarshal(raw, &rankBody); err != nil {
		t.Fatalf("decode rankings: %v", err)
	}
	var t1Score, t3Score float64
	var foundT1, foundT3, foundBluff bool
	for _, row := range rankBody.Rankings {
		if row.CandidateID == t1ID {
			t1Score, foundT1 = row.FinalMatchScore, true
		} else if row.CandidateID == t3ID {
			t3Score, foundT3 = row.FinalMatchScore, true
		} else if row.CandidateID == bID {
			foundBluff = true
		}
	}
	if !foundT1 || !foundT3 || foundBluff {
		t.Fatalf("unexpected ranking eligibility: foundT1=%v foundT3=%v foundBluff=%v", foundT1, foundT3, foundBluff)
	}
	if t1Score != t3Score {
		t.Fatalf("Tier-1 vs Tier-3 score drift! t1=%.4f t3=%.4f", t1Score, t3Score)
	}

	// 7. Evidence drawer check: zero PII
	resp, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/vacancies/"+vacID+"/candidates/"+t3ID+"/evidence", recToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("evidence %d: %s", resp.StatusCode, string(raw))
	}
	evLower := strings.ToLower(string(raw))
	for _, forbidden := range []string{"suresh", t3Email, "shree ganesh"} {
		if strings.Contains(evLower, forbidden) {
			t.Fatalf("PII leaked in evidence drawer: %q", forbidden)
		}
	}

	// 8. Mutual Reveal Protocol: 403 BEFORE consent -> Shortlist -> Invite -> Consent -> 200 DECRYPTED + Audit Log
	resp, _ = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/reveals/"+vacID+"/"+t3ID, recToken, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden before consent, got %d", resp.StatusCode)
	}

	resp, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/vacancies/"+vacID+"/shortlist/"+t3ID, recToken, map[string]any{"unlock_jd_prep": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("shortlist %d: %s", resp.StatusCode, string(raw))
	}

	resp, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/reveals/invites", t3Tok, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"jd_prep_unlocked":true`) {
		t.Fatalf("invites %d: %s", resp.StatusCode, string(raw))
	}

	resp, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/reveals/"+vacID+"/consent", t3Tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("consent %d: %s", resp.StatusCode, string(raw))
	}

	resp, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/reveals/"+vacID+"/"+t3ID, recToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reveal after consent %d: %s", resp.StatusCode, string(raw))
	}
	var revealed map[string]any
	_ = json.Unmarshal(raw, &revealed)
	if revealed["full_name"] != "Suresh Kumar" || revealed["email"] != t3Email || revealed["audit_log_id"] == "" {
		t.Fatalf("unexpected revealed contact: %+v", revealed)
	}

	// Verify audit log row persisted
	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM core_identity.reveal_audit_log WHERE vacancy_id = $1::uuid AND candidate_id = $2::uuid`, vacID, t3ID).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("expected 1 reveal_audit_log entry, got %d (err=%v)", auditCount, err)
	}

	t.Logf("E2E PASSED: Tier-1 (%.4f) == Tier-3 (%.4f), bluffer excluded, zero PII leaked, audited reveal unlocked!", t1Score, t3Score)

	// Cleanup synthetic test rows
	_, _ = pool.Exec(ctx, `DELETE FROM blind_assessment.vacancies WHERE id = $1::uuid`, vacID)
	for _, uid := range []string{t1ID, t3ID, bID} {
		_, _ = pool.Exec(ctx, `DELETE FROM blind_assessment.blind_profiles WHERE candidate_id = $1::uuid`, uid)
		_, _ = pool.Exec(ctx, `DELETE FROM core_identity.users WHERE id = $1::uuid`, uid)
	}
	_, _ = pool.Exec(ctx, `DELETE FROM core_identity.companies WHERE owner_id = $1::uuid`, recSess["user_id"].(string))
	_, _ = pool.Exec(ctx, `DELETE FROM core_identity.users WHERE id = $1::uuid`, recSess["user_id"].(string))
}
