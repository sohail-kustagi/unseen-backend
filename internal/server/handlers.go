package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"unseen-talent/core-go/internal/auth"
	"unseen-talent/core-go/internal/config"
	"unseen-talent/core-go/internal/embedclient"
	"unseen-talent/core-go/internal/ranker"
	"unseen-talent/core-go/internal/vault"
)

type Server struct {
	cfg      *config.Settings
	pool     *pgxpool.Pool
	authMgr  *auth.Manager
	embedder embedclient.Embedder
	aesKey   []byte
}

func New(cfg *config.Settings, pool *pgxpool.Pool, embedder embedclient.Embedder) (*Server, error) {
	key, err := cfg.VaultAESKey()
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:      cfg,
		pool:     pool,
		authMgr:  auth.NewManager(cfg.CoreGo.JWTSecret, cfg.CoreGo.JWTTTLHours),
		embedder: embedder,
		aesKey:   key,
	}, nil
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", s.handleHealth)

	// Auth & Identity
	mux.HandleFunc("POST /api/v1/auth/register", s.handleRegister)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("GET /api/v1/auth/me", s.authMgr.RequireAuth(s.handleMe))

	// Companies (Recruiter)
	mux.HandleFunc("POST /api/v1/companies", s.authMgr.RequireRole("RECRUITER", s.handleCreateCompany))
	mux.HandleFunc("GET /api/v1/companies/me", s.authMgr.RequireRole("RECRUITER", s.handleGetMyCompany))

	// Vacancies & Hybrid Ranking
	mux.HandleFunc("POST /api/v1/vacancies", s.authMgr.RequireRole("RECRUITER", s.handleCreateVacancy))
	mux.HandleFunc("GET /api/v1/vacancies", s.authMgr.RequireAuth(s.handleListVacancies))
	mux.HandleFunc("GET /api/v1/vacancies/{id}", s.authMgr.RequireAuth(s.handleGetVacancy))
	mux.HandleFunc("GET /api/v1/vacancies/{id}/rankings", s.authMgr.RequireRole("RECRUITER", s.handleRankings))
	mux.HandleFunc("GET /api/v1/vacancies/{id}/candidates/{candidate_id}/evidence", s.authMgr.RequireRole("RECRUITER", s.handleCandidateEvidence))
	mux.HandleFunc("POST /api/v1/vacancies/{id}/shortlist/{candidate_id}", s.authMgr.RequireRole("RECRUITER", s.handleShortlist))

	// Mutual Opt-In PII Reveal
	mux.HandleFunc("GET /api/v1/reveals/invites", s.authMgr.RequireRole("CANDIDATE", s.handleCandidateInvites))
	mux.HandleFunc("POST /api/v1/reveals/{vacancy_id}/consent", s.authMgr.RequireRole("CANDIDATE", s.handleCandidateConsent))
	mux.HandleFunc("GET /api/v1/reveals/{vacancy_id}/{candidate_id}", s.authMgr.RequireRole("RECRUITER", s.handleRecruiterReveal))

	// Internal RPC called by Python AI scrubber
	mux.HandleFunc("POST /internal/v1/vault/resume-meta", s.handleInternalResumeMeta)

	return s.withCORS(mux)
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	allowed := map[string]bool{}
	for _, o := range s.cfg.App.CORSOrigins {
		allowed[o] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && (allowed[origin] || len(allowed) == 0) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Candidate-Id")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(dst)
}

func isValidTrack(t string) bool {
	switch t {
	case "BACKEND", "FRONTEND", "DATA", "QA", "DEVOPS":
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// Health
// ---------------------------------------------------------------------------

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	dbOK := s.pool.Ping(r.Context()) == nil
	status := http.StatusOK
	state := "ok"
	if !dbOK {
		status = http.StatusServiceUnavailable
		state = "degraded"
	}
	writeJSON(w, status, map[string]any{
		"status":            state,
		"service":           "core-go",
		"db_connected":      dbOK,
		"embedding_version": s.cfg.Embeddings.Version,
	})
}

// ---------------------------------------------------------------------------
// Auth & Identity
// ---------------------------------------------------------------------------

type registerRequest struct {
	Email                string `json:"email"`
	Password             string `json:"password"`
	Role                 string `json:"role"`
	FullName             string `json:"full_name"`
	Phone                string `json:"phone"`
	CompanyName          string `json:"company_name"`
	CompanyDomain        string `json:"company_domain"`
	InstitutionTierAudit *int16 `json:"institution_tier_audit"`
}

type authSessionResponse struct {
	AccessToken  string `json:"access_token"`
	UserID       string `json:"user_id"`
	Role         string `json:"role"`
	PublicHandle string `json:"public_handle,omitempty"`
	CompanyID    string `json:"company_id,omitempty"`
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	req.Role = strings.ToUpper(strings.TrimSpace(req.Role))
	if req.Email == "" || !strings.Contains(req.Email, "@") {
		writeErr(w, http.StatusBadRequest, "valid email is required")
		return
	}
	if len(req.Password) < 6 {
		writeErr(w, http.StatusBadRequest, "password must be at least 6 characters")
		return
	}
	if req.Role != "CANDIDATE" && req.Role != "RECRUITER" {
		writeErr(w, http.StatusBadRequest, "role must be CANDIDATE or RECRUITER")
		return
	}
	if req.Role == "CANDIDATE" && strings.TrimSpace(req.FullName) == "" {
		writeErr(w, http.StatusBadRequest, "full_name is required for candidates")
		return
	}

	pwHash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to hash password")
		return
	}
	emailHMAC := vault.EmailHMAC(s.cfg.CoreGo.EmailHMACSecret, req.Email)
	userID := uuid.NewString()

	ctx := r.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db transaction failed")
		return
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx,
		`INSERT INTO core_identity.users (id, role, email_hmac, password_hash) VALUES ($1::uuid, $2, $3, $4)`,
		userID, req.Role, emailHMAC, pwHash,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "duplicate") || strings.Contains(err.Error(), "23505") {
			writeErr(w, http.StatusConflict, "account with this email already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to create user")
		return
	}

	var publicHandle, companyID string
	if req.Role == "CANDIDATE" {
		publicHandle = vault.DerivePublicHandle(s.cfg.App.HandleHMACSecret, userID)
		encName, err := vault.EncryptAESGCM(s.aesKey, strings.TrimSpace(req.FullName))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "vault encryption failed")
			return
		}
		encEmail, err := vault.EncryptAESGCM(s.aesKey, req.Email)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "vault encryption failed")
			return
		}
		var encPhone []byte
		if strings.TrimSpace(req.Phone) != "" {
			encPhone, err = vault.EncryptAESGCM(s.aesKey, strings.TrimSpace(req.Phone))
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "vault encryption failed")
				return
			}
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO core_identity.candidate_pii_vault (
				user_id, public_handle, encrypted_full_name, encrypted_email, encrypted_phone, institution_tier_audit
			) VALUES ($1::uuid, $2, $3, $4, $5, $6)`,
			userID, publicHandle, encName, encEmail, encPhone, req.InstitutionTierAudit,
		)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "failed to initialize pii vault")
			return
		}
	} else {
		companyID = uuid.NewString()
		name := strings.TrimSpace(req.CompanyName)
		if name == "" {
			name = "Recruiter Workspace"
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO core_identity.companies (id, owner_id, name, domain, verified) VALUES ($1::uuid, $2::uuid, $3, $4, FALSE)`,
			companyID, userID, name, nullIfEmpty(req.CompanyDomain),
		)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "failed to initialize company")
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to commit registration")
		return
	}

	tok, err := s.authMgr.IssueToken(userID, req.Role, publicHandle)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to issue token")
		return
	}

	writeJSON(w, http.StatusCreated, authSessionResponse{
		AccessToken:  tok,
		UserID:       userID,
		Role:         req.Role,
		PublicHandle: publicHandle,
		CompanyID:    companyID,
	})
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	emailHMAC := vault.EmailHMAC(s.cfg.CoreGo.EmailHMACSecret, req.Email)
	var userID, role, pwHash string
	err := s.pool.QueryRow(r.Context(),
		`SELECT id::text, role, password_hash FROM core_identity.users WHERE email_hmac = $1`,
		emailHMAC,
	).Scan(&userID, &role, &pwHash)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	if !auth.VerifyPassword(req.Password, pwHash) {
		writeErr(w, http.StatusUnauthorized, "invalid credentials")
		return
	}

	var publicHandle, companyID string
	if role == "CANDIDATE" {
		_ = s.pool.QueryRow(r.Context(),
			`SELECT public_handle FROM core_identity.candidate_pii_vault WHERE user_id = $1::uuid`, userID,
		).Scan(&publicHandle)
	} else if role == "RECRUITER" {
		_ = s.pool.QueryRow(r.Context(),
			`SELECT id::text FROM core_identity.companies WHERE owner_id = $1::uuid ORDER BY created_at ASC LIMIT 1`, userID,
		).Scan(&companyID)
	}

	tok, err := s.authMgr.IssueToken(userID, role, publicHandle)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to issue token")
		return
	}
	writeJSON(w, http.StatusOK, authSessionResponse{
		AccessToken:  tok,
		UserID:       userID,
		Role:         role,
		PublicHandle: publicHandle,
		CompanyID:    companyID,
	})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFromContext(r.Context())
	resp := map[string]any{
		"user_id":       claims.Subject,
		"role":          claims.Role,
		"public_handle": claims.PublicHandle,
	}
	if claims.Role == "RECRUITER" {
		var companyID, name string
		err := s.pool.QueryRow(r.Context(),
			`SELECT id::text, name FROM core_identity.companies WHERE owner_id = $1::uuid ORDER BY created_at ASC LIMIT 1`,
			claims.Subject,
		).Scan(&companyID, &name)
		if err == nil {
			resp["company_id"] = companyID
			resp["company_name"] = name
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------------------
// Companies
// ---------------------------------------------------------------------------

type createCompanyRequest struct {
	Name   string `json:"name"`
	Domain string `json:"domain"`
}

func (s *Server) handleCreateCompany(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFromContext(r.Context())
	var req createCompanyRequest
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeErr(w, http.StatusBadRequest, "company name is required")
		return
	}
	id := uuid.NewString()
	_, err := s.pool.Exec(r.Context(),
		`INSERT INTO core_identity.companies (id, owner_id, name, domain, verified) VALUES ($1::uuid, $2::uuid, $3, $4, FALSE)`,
		id, claims.Subject, strings.TrimSpace(req.Name), nullIfEmpty(req.Domain),
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to create company")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":       id,
		"owner_id": claims.Subject,
		"name":     strings.TrimSpace(req.Name),
		"domain":   req.Domain,
		"verified": false,
	})
}

func (s *Server) handleGetMyCompany(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFromContext(r.Context())
	var id, name string
	var domain *string
	var verified bool
	var createdAt time.Time
	err := s.pool.QueryRow(r.Context(),
		`SELECT id::text, name, domain, verified, created_at FROM core_identity.companies WHERE owner_id = $1::uuid ORDER BY created_at ASC LIMIT 1`,
		claims.Subject,
	).Scan(&id, &name, &domain, &verified, &createdAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "company not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "query failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":         id,
		"owner_id":   claims.Subject,
		"name":       name,
		"domain":     domain,
		"verified":   verified,
		"created_at": createdAt,
	})
}

// ---------------------------------------------------------------------------
// Vacancies
// ---------------------------------------------------------------------------

type createVacancyRequest struct {
	Title             string             `json:"title"`
	RoleTrack         string             `json:"role_track"`
	MustHaveSkills    []string           `json:"must_have_skills"`
	NiceToHaveSkills  []string           `json:"nice_to_have_skills"`
	MinVerifiedTotal  *float64           `json:"min_verified_total"`
	RubricWeightsJSON map[string]float64 `json:"rubric_weights_json"`
	AlphaRubricWeight *float64           `json:"alpha_rubric_weight"`
	BlindJDSummary    string             `json:"blind_jd_summary"`
}

func (s *Server) getRecruiterCompanyID(ctx context.Context, recruiterID string) (string, error) {
	var cid string
	err := s.pool.QueryRow(ctx,
		`SELECT id::text FROM core_identity.companies WHERE owner_id = $1::uuid ORDER BY created_at ASC LIMIT 1`,
		recruiterID,
	).Scan(&cid)
	return cid, err
}

func (s *Server) handleCreateVacancy(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFromContext(r.Context())
	var req createVacancyRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	req.RoleTrack = strings.ToUpper(strings.TrimSpace(req.RoleTrack))
	req.BlindJDSummary = strings.TrimSpace(req.BlindJDSummary)
	if req.Title == "" || !isValidTrack(req.RoleTrack) || len(req.BlindJDSummary) < 10 {
		writeErr(w, http.StatusBadRequest, "title, valid role_track, and blind_jd_summary (>=10 chars) are required")
		return
	}

	weights, err := ranker.NormalizeWeights(req.RubricWeightsJSON)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	minTotal := 6.0
	if req.MinVerifiedTotal != nil {
		minTotal = *req.MinVerifiedTotal
	}
	if minTotal < 0 || minTotal > 12 {
		writeErr(w, http.StatusBadRequest, "min_verified_total must be between 0 and 12")
		return
	}
	alpha := 0.65
	if req.AlphaRubricWeight != nil {
		alpha = *req.AlphaRubricWeight
	}
	if alpha < 0.40 || alpha > 0.90 {
		writeErr(w, http.StatusBadRequest, "alpha_rubric_weight must be between 0.40 and 0.90")
		return
	}

	companyID, err := s.getRecruiterCompanyID(r.Context(), claims.Subject)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "recruiter company not found; create a company first")
		return
	}

	// Build canonical JD embedding string aligned with Python's candidate embedding format
	sortedSkills := make([]string, 0, len(req.MustHaveSkills)+len(req.NiceToHaveSkills))
	for _, sk := range append(append([]string(nil), req.MustHaveSkills...), req.NiceToHaveSkills...) {
		if strings.TrimSpace(sk) != "" {
			sortedSkills = append(sortedSkills, strings.ToLower(strings.TrimSpace(sk)))
		}
	}
	sort.Strings(sortedSkills)
	embedInput := fmt.Sprintf("track:%s\nskills:%s\n%s: %s", req.RoleTrack, strings.Join(sortedSkills, ", "), req.Title, req.BlindJDSummary)

	vec, embVer, err := s.embedder.EmbedJD(r.Context(), embedInput)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("failed to vectorize JD via AI embedding service: %v", err))
		return
	}
	if req.MustHaveSkills == nil {
		req.MustHaveSkills = []string{}
	}
	if req.NiceToHaveSkills == nil {
		req.NiceToHaveSkills = []string{}
	}
	weightsJSON, _ := json.Marshal(weights)
	vacID := uuid.NewString()
	var createdAt time.Time

	err = s.pool.QueryRow(r.Context(),
		`INSERT INTO blind_assessment.vacancies (
			id, company_id, title, role_track, must_have_skills, nice_to_have_skills,
			min_verified_total, rubric_weights_json, alpha_rubric_weight, blind_jd_summary,
			embedding_version, jd_embedding, status
		) VALUES (
			$1::uuid, $2::uuid, $3, $4, $5::text[], $6::text[],
			$7, $8::jsonb, $9, $10,
			$11, $12::vector, 'OPEN'
		) RETURNING created_at`,
		vacID, companyID, req.Title, req.RoleTrack, req.MustHaveSkills, req.NiceToHaveSkills,
		minTotal, string(weightsJSON), alpha, req.BlindJDSummary,
		embVer, embedclient.FormatPgVector(vec),
	).Scan(&createdAt)
	if err != nil {
		log.Printf("insert vacancy error: %v", err)
		writeErr(w, http.StatusInternalServerError, "failed to create vacancy")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":                  vacID,
		"company_id":          companyID,
		"title":               req.Title,
		"role_track":          req.RoleTrack,
		"must_have_skills":    req.MustHaveSkills,
		"nice_to_have_skills": req.NiceToHaveSkills,
		"min_verified_total":  minTotal,
		"rubric_weights_json": weights,
		"alpha_rubric_weight": alpha,
		"blind_jd_summary":    req.BlindJDSummary,
		"embedding_version":   embVer,
		"status":              "OPEN",
		"created_at":          createdAt,
	})
}

func (s *Server) handleListVacancies(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFromContext(r.Context())
	query := `
		SELECT v.id::text, v.company_id::text, v.title, v.role_track,
		       v.must_have_skills, v.nice_to_have_skills, v.min_verified_total,
		       v.rubric_weights_json, v.alpha_rubric_weight, v.blind_jd_summary,
		       v.embedding_version, v.status, v.created_at
		FROM blind_assessment.vacancies v
	`
	args := []any{}
	if claims.Role == "RECRUITER" {
		cid, err := s.getRecruiterCompanyID(r.Context(), claims.Subject)
		if err == nil {
			query += ` WHERE v.company_id = $1::uuid`
			args = append(args, cid)
		}
	} else {
		query += ` WHERE v.status = 'OPEN'`
	}
	query += ` ORDER BY v.created_at DESC`

	rows, err := s.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to list vacancies")
		return
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		item, err := scanVacancy(rows)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "scan error")
			return
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"vacancies": out})
}

func (s *Server) handleGetVacancy(w http.ResponseWriter, r *http.Request) {
	vacID := r.PathValue("id")
	if _, err := uuid.Parse(vacID); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid vacancy id")
		return
	}
	row := s.pool.QueryRow(r.Context(),
		`SELECT id::text, company_id::text, title, role_track,
		        must_have_skills, nice_to_have_skills, min_verified_total,
		        rubric_weights_json, alpha_rubric_weight, blind_jd_summary,
		        embedding_version, status, created_at
		 FROM blind_assessment.vacancies WHERE id = $1::uuid`, vacID,
	)
	item, err := scanVacancy(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "vacancy not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "query failed")
		return
	}
	writeJSON(w, http.StatusOK, item)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanVacancy(rs rowScanner) (map[string]any, error) {
	var id, companyID, title, roleTrack, blindSummary, embVer, status string
	var mustHave, niceHave []string
	var minTotal, alpha float64
	var weightsRaw []byte
	var createdAt time.Time
	if err := rs.Scan(&id, &companyID, &title, &roleTrack, &mustHave, &niceHave, &minTotal, &weightsRaw, &alpha, &blindSummary, &embVer, &status, &createdAt); err != nil {
		return nil, err
	}
	var weights map[string]any
	_ = json.Unmarshal(weightsRaw, &weights)
	return map[string]any{
		"id":                  id,
		"company_id":          companyID,
		"title":               title,
		"role_track":          roleTrack,
		"must_have_skills":    mustHave,
		"nice_to_have_skills": niceHave,
		"min_verified_total":  minTotal,
		"rubric_weights_json": weights,
		"alpha_rubric_weight": alpha,
		"blind_jd_summary":    blindSummary,
		"embedding_version":   embVer,
		"status":              status,
		"created_at":          createdAt,
	}, nil
}

// ---------------------------------------------------------------------------
// Hybrid Deterministic + pgvector Ranker
// ---------------------------------------------------------------------------

type revealedContact struct {
	FullName   string    `json:"full_name"`
	Email      string    `json:"email"`
	Phone      string    `json:"phone,omitempty"`
	RevealedAt time.Time `json:"revealed_at"`
}

type rankedCandidateRow struct {
	CandidateID        string                 `json:"candidate_id"`
	PublicHandle       string                 `json:"public_handle"`
	ScorecardID        string                 `json:"scorecard_id"`
	FinalMatchScore    float64                `json:"final_match_score"`
	WeightedRubricNorm float64                `json:"weighted_rubric_norm"`
	VectorSimilarity   float64                `json:"vector_similarity"`
	CanonicalTotal     int                    `json:"canonical_total"`
	DimensionScores    ranker.DimensionScores `json:"dimension_scores"`
	VerifiedMustHaves  []string               `json:"verified_must_haves"`
	IntegrityTier      string                 `json:"integrity_tier"`
	ShortlistStatus    string                 `json:"shortlist_status"`
	JDPrepUnlocked     bool                   `json:"jd_prep_unlocked"`
	RevealedContact    *revealedContact       `json:"revealed_contact,omitempty"`
}

func (s *Server) handleRankings(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFromContext(r.Context())
	vacID := r.PathValue("id")
	if _, err := uuid.Parse(vacID); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid vacancy id")
		return
	}

	ctx := r.Context()
	companyID, err := s.getRecruiterCompanyID(ctx, claims.Subject)
	if err != nil {
		writeErr(w, http.StatusForbidden, "recruiter company not found")
		return
	}

	var vacCompanyID, roleTrack string
	var mustHave, niceHave []string
	var minTotal, alpha float64
	var weightsRaw []byte
	err = s.pool.QueryRow(ctx,
		`SELECT company_id::text, role_track, must_have_skills, nice_to_have_skills,
		        min_verified_total, rubric_weights_json, alpha_rubric_weight
		 FROM blind_assessment.vacancies WHERE id = $1::uuid`, vacID,
	).Scan(&vacCompanyID, &roleTrack, &mustHave, &niceHave, &minTotal, &weightsRaw, &alpha)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "vacancy not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to load vacancy")
		return
	}
	if vacCompanyID != companyID {
		writeErr(w, http.StatusForbidden, "vacancy belongs to another company")
		return
	}

	var rawWeights map[string]float64
	_ = json.Unmarshal(weightsRaw, &rawWeights)
	normWeights, err := ranker.NormalizeWeights(rawWeights)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "invalid stored rubric weights")
		return
	}
	vacSpec := ranker.VacancySpec{
		MustHaveSkills:    mustHave,
		NiceToHaveSkills:  niceHave,
		MinVerifiedTotal:  minTotal,
		Weights:           normWeights,
		AlphaRubricWeight: alpha,
	}

	// Stage 1 SQL: Fetch latest completed scorecard per candidate for matching role_track.
	// College name, GPA, email, and name are PHYSICALLY EXCLUDED from this query.
	rows, err := s.pool.Query(ctx, `
		WITH latest_scorecards AS (
			SELECT DISTINCT ON (sc.candidate_id)
				sc.id::text AS scorecard_id,
				sc.candidate_id::text AS candidate_id,
				sc.score_fundamentals,
				sc.score_problem_solving,
				sc.score_system_tradeoffs,
				sc.score_logic_clarity,
				sc.canonical_total,
				sc.verified_skills_json,
				sess.integrity_tier
			FROM blind_assessment.scorecards sc
			JOIN blind_assessment.assessment_sessions sess ON sess.id = sc.session_id
			WHERE sc.role_track = $2
			  AND sess.status = 'COMPLETED'
			  AND sess.integrity_tier != 'FLAGGED_HIGH'
			  AND sc.canonical_total >= $3
			ORDER BY sc.candidate_id, sc.created_at DESC
		)
		SELECT
			ls.candidate_id,
			bp.public_handle,
			ls.scorecard_id,
			ls.score_fundamentals,
			ls.score_problem_solving,
			ls.score_system_tradeoffs,
			ls.score_logic_clarity,
			ls.canonical_total,
			bp.extracted_skills,
			ls.verified_skills_json,
			ls.integrity_tier,
			GREATEST(0.0, 1.0 - (bp.skill_embedding <=> v.jd_embedding)) AS vector_similarity,
			COALESCE(sl.status, 'RANKED') AS shortlist_status,
			COALESCE(sl.jd_prep_unlocked, FALSE) AS jd_prep_unlocked
		FROM latest_scorecards ls
		JOIN blind_assessment.blind_profiles bp ON bp.candidate_id = ls.candidate_id::uuid
		JOIN blind_assessment.vacancies v ON v.id = $1::uuid
		LEFT JOIN core_identity.users u ON u.id = ls.candidate_id::uuid
		LEFT JOIN blind_assessment.shortlists sl
			ON sl.vacancy_id = v.id AND sl.candidate_id = ls.candidate_id::uuid
		WHERE COALESCE(u.visibility_opt_in, TRUE) = TRUE
	`, vacID, roleTrack, minTotal)
	if err != nil {
		log.Printf("rankings query error: %v", err)
		writeErr(w, http.StatusInternalServerError, "rankings query failed")
		return
	}
	defer rows.Close()

	results := make([]rankedCandidateRow, 0)
	for rows.Next() {
		var sig ranker.CandidateSignal
		var verifiedRaw []byte
		var slStatus string
		var prepUnlocked bool
		if err := rows.Scan(
			&sig.CandidateID,
			&sig.PublicHandle,
			&sig.ScorecardID,
			&sig.Scores.Fundamentals,
			&sig.Scores.ProblemSolving,
			&sig.Scores.SystemTradeoffs,
			&sig.Scores.LogicClarity,
			&sig.CanonicalTotal,
			&sig.ExtractedSkills,
			&verifiedRaw,
			&sig.IntegrityTier,
			&sig.VectorSimilarity,
			&slStatus,
			&prepUnlocked,
		); err != nil {
			writeErr(w, http.StatusInternalServerError, "failed scanning ranking row")
			return
		}
		_ = json.Unmarshal(verifiedRaw, &sig.VerifiedSkills)

		bd, eligible := ranker.ComputeHybridScore(sig, vacSpec)
		if !eligible {
			continue
		}

		results = append(results, rankedCandidateRow{
			CandidateID:        sig.CandidateID,
			PublicHandle:       sig.PublicHandle,
			ScorecardID:        sig.ScorecardID,
			FinalMatchScore:    bd.FinalMatchScore,
			WeightedRubricNorm: bd.WeightedRubricNorm,
			VectorSimilarity:   bd.VectorSimilarity,
			CanonicalTotal:     sig.CanonicalTotal,
			DimensionScores:    sig.Scores,
			VerifiedMustHaves:  bd.VerifiedMustHaves,
			IntegrityTier:      sig.IntegrityTier,
			ShortlistStatus:    slStatus,
			JDPrepUnlocked:     prepUnlocked,
		})
	}

	// Deterministic sort: final_match_score DESC, canonical_total DESC, public_handle ASC
	sort.Slice(results, func(i, j int) bool {
		if results[i].FinalMatchScore != results[j].FinalMatchScore {
			return results[i].FinalMatchScore > results[j].FinalMatchScore
		}
		if results[i].CanonicalTotal != results[j].CanonicalTotal {
			return results[i].CanonicalTotal > results[j].CanonicalTotal
		}
		return results[i].PublicHandle < results[j].PublicHandle
	})

	// Upsert shortlist score breakdown (preserving existing status & jd_prep_unlocked)
	for i := range results {
		row := &results[i]
		_, err := s.pool.Exec(ctx, `
			INSERT INTO blind_assessment.shortlists (
				vacancy_id, candidate_id, scorecard_id,
				weighted_rubric_norm, vector_similarity, final_match_score,
				status, jd_prep_unlocked, updated_at
			) VALUES (
				$1::uuid, $2::uuid, $3::uuid, $4, $5, $6, 'RANKED', FALSE, NOW()
			)
			ON CONFLICT (vacancy_id, candidate_id) DO UPDATE SET
				scorecard_id         = EXCLUDED.scorecard_id,
				weighted_rubric_norm = EXCLUDED.weighted_rubric_norm,
				vector_similarity    = EXCLUDED.vector_similarity,
				final_match_score    = EXCLUDED.final_match_score,
				updated_at           = NOW()
		`, vacID, row.CandidateID, row.ScorecardID, row.WeightedRubricNorm, row.VectorSimilarity, row.FinalMatchScore)
		if err != nil {
			log.Printf("shortlist upsert warning: %v", err)
		}

		// Decrypt contact ONLY when mutual reveal has completed
		if row.ShortlistStatus == "REVEALED" {
			if contact, err := s.decryptCandidateContact(ctx, vacID, row.CandidateID); err == nil {
				row.RevealedContact = contact
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"vacancy_id": vacID,
		"count":      len(results),
		"rankings":   results,
	})
}

func (s *Server) decryptCandidateContact(ctx context.Context, vacID, candidateID string) (*revealedContact, error) {
	var encName, encEmail, encPhone []byte
	err := s.pool.QueryRow(ctx,
		`SELECT encrypted_full_name, encrypted_email, encrypted_phone
		 FROM core_identity.candidate_pii_vault WHERE user_id = $1::uuid`,
		candidateID,
	).Scan(&encName, &encEmail, &encPhone)
	if err != nil {
		return nil, err
	}
	name, err := vault.DecryptAESGCM(s.aesKey, encName)
	if err != nil {
		return nil, err
	}
	email, err := vault.DecryptAESGCM(s.aesKey, encEmail)
	if err != nil {
		return nil, err
	}
	var phone string
	if len(encPhone) > 0 {
		phone, _ = vault.DecryptAESGCM(s.aesKey, encPhone)
	}
	var revealedAt time.Time
	_ = s.pool.QueryRow(ctx,
		`SELECT revealed_at FROM core_identity.reveal_audit_log
		 WHERE vacancy_id = $1::uuid AND candidate_id = $2::uuid
		 ORDER BY revealed_at DESC LIMIT 1`,
		vacID, candidateID,
	).Scan(&revealedAt)
	if revealedAt.IsZero() {
		revealedAt = time.Now().UTC()
	}
	return &revealedContact{
		FullName:   name,
		Email:      email,
		Phone:      phone,
		RevealedAt: revealedAt,
	}, nil
}

// ---------------------------------------------------------------------------
// Evidence Slide-Over Drawer (Zero PII)
// ---------------------------------------------------------------------------

func (s *Server) handleCandidateEvidence(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFromContext(r.Context())
	vacID := r.PathValue("id")
	candidateID := r.PathValue("candidate_id")
	if _, err := uuid.Parse(vacID); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid vacancy id")
		return
	}
	if _, err := uuid.Parse(candidateID); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid candidate id")
		return
	}

	ctx := r.Context()
	companyID, err := s.getRecruiterCompanyID(ctx, claims.Subject)
	if err != nil {
		writeErr(w, http.StatusForbidden, "recruiter company not found")
		return
	}
	var vacCompanyID string
	err = s.pool.QueryRow(ctx, `SELECT company_id::text FROM blind_assessment.vacancies WHERE id = $1::uuid`, vacID).Scan(&vacCompanyID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "vacancy not found")
		return
	}
	if vacCompanyID != companyID {
		writeErr(w, http.StatusForbidden, "vacancy belongs to another company")
		return
	}

	var scorecardID, sessionID, publicHandle, roleTrack, integrityTier, shortlistStatus string
	var canonicalTotal int
	var finalMatchScore float64
	var jdPrepUnlocked bool
	var evalRaw, skillsRaw, strengthsRaw, claimsRaw, cheatRaw []byte
	var extractedSkills []string
	err = s.pool.QueryRow(ctx, `
		SELECT sc.id::text, sc.session_id::text, bp.public_handle, sc.role_track, sc.canonical_total,
		       sc.evidence_citations_json, sc.verified_skills_json, sc.strengths_json,
		       bp.blinded_claims_json, bp.extracted_skills,
		       sess.integrity_tier, sess.cheat_signals_json,
		       COALESCE(sl.final_match_score, 0.0),
		       COALESCE(sl.status, 'RANKED'),
		       COALESCE(sl.jd_prep_unlocked, FALSE)
		FROM blind_assessment.scorecards sc
		JOIN blind_assessment.blind_profiles bp ON bp.candidate_id = sc.candidate_id
		JOIN blind_assessment.assessment_sessions sess ON sess.id = sc.session_id
		LEFT JOIN blind_assessment.shortlists sl
		  ON sl.vacancy_id = $2::uuid AND sl.candidate_id = sc.candidate_id
		WHERE sc.candidate_id = $1::uuid
		ORDER BY sc.created_at DESC LIMIT 1
	`, candidateID, vacID).Scan(
		&scorecardID, &sessionID, &publicHandle, &roleTrack, &canonicalTotal,
		&evalRaw, &skillsRaw, &strengthsRaw,
		&claimsRaw, &extractedSkills,
		&integrityTier, &cheatRaw,
		&finalMatchScore, &shortlistStatus, &jdPrepUnlocked,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "evidence not found for candidate")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to load evidence")
		return
	}

	turnRows, err := s.pool.Query(ctx, `
		SELECT turn_index, target_dimension, difficulty_level, question_text, answer_text, response_latency_ms, created_at
		FROM blind_assessment.assessment_turns
		WHERE session_id = $1::uuid ORDER BY turn_index ASC
	`, sessionID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load transcript turns")
		return
	}
	defer turnRows.Close()

	turns := []map[string]any{}
	for turnRows.Next() {
		var idx, diff int
		var dim, q string
		var ans *string
		var lat *int
		var createdAt time.Time
		if err := turnRows.Scan(&idx, &dim, &diff, &q, &ans, &lat, &createdAt); err != nil {
			continue
		}
		turns = append(turns, map[string]any{
			"turn_index":          idx,
			"target_dimension":    dim,
			"difficulty_level":    diff,
			"question_text":       q,
			"answer_text":         ans,
			"response_latency_ms": lat,
			"created_at":          createdAt,
		})
	}

	var evals, strengths, blindClaims, cheatSignals any
	_ = json.Unmarshal(evalRaw, &evals)
	_ = json.Unmarshal(strengthsRaw, &strengths)
	_ = json.Unmarshal(claimsRaw, &blindClaims)
	_ = json.Unmarshal(cheatRaw, &cheatSignals)

	// Convert stored verified_skills_json map into sorted [{skill_tag, verified_level}] slice matching FRONTEND_SPEC.md
	verifiedSkillsMap := map[string]float64{}
	_ = json.Unmarshal(skillsRaw, &verifiedSkillsMap)
	verifiedSkills := make([]map[string]any, 0, len(verifiedSkillsMap))
	for k, v := range verifiedSkillsMap {
		verifiedSkills = append(verifiedSkills, map[string]any{
			"skill_tag":      k,
			"verified_level": v,
		})
	}
	sort.Slice(verifiedSkills, func(i, j int) bool {
		li := verifiedSkills[i]["verified_level"].(float64)
		lj := verifiedSkills[j]["verified_level"].(float64)
		if li != lj {
			return li > lj
		}
		return verifiedSkills[i]["skill_tag"].(string) < verifiedSkills[j]["skill_tag"].(string)
	})

	writeJSON(w, http.StatusOK, map[string]any{
		// Top-level fields (kept for backward compatibility)
		"candidate_id":        candidateID,
		"public_handle":       publicHandle,
		"role_track":          roleTrack,
		"canonical_total":     canonicalTotal,
		"evaluations":         evals,
		"verified_skills":     verifiedSkills,
		"key_strengths":       strengths,
		"blinded_claims_json": blindClaims,
		"extracted_skills":    extractedSkills,
		"integrity_tier":      integrityTier,
		"cheat_signals_json":  cheatSignals,
		"turns":               turns,
		// Nested bundle expected by CandidateEvidenceDrawer
		"candidate": map[string]any{
			"candidate_id":      candidateID,
			"public_handle":     publicHandle,
			"scorecard_id":      scorecardID,
			"final_match_score": finalMatchScore,
			"canonical_total":   canonicalTotal,
			"integrity_tier":    integrityTier,
			"shortlist_status":  shortlistStatus,
			"jd_prep_unlocked":  jdPrepUnlocked,
		},
		"scorecard": map[string]any{
			"scorecard_id":    scorecardID,
			"session_id":      sessionID,
			"public_handle":   publicHandle,
			"role_track":      roleTrack,
			"canonical_total": canonicalTotal,
			"evaluations":     evals,
			"verified_skills": verifiedSkills,
			"key_strengths":   strengths,
		},
		"transcript": turns,
		"blind_profile": map[string]any{
			"candidate_id":        candidateID,
			"public_handle":       publicHandle,
			"primary_track":       roleTrack,
			"extracted_skills":    extractedSkills,
			"blinded_claims_json": blindClaims,
		},
	})
}

// ---------------------------------------------------------------------------
// Shortlist & Mutual Opt-In PII Reveal
// ---------------------------------------------------------------------------

type shortlistRequest struct {
	UnlockJDPrep *bool `json:"unlock_jd_prep"`
}

func (s *Server) handleShortlist(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFromContext(r.Context())
	vacID := r.PathValue("id")
	candidateID := r.PathValue("candidate_id")
	if _, err := uuid.Parse(vacID); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid vacancy id")
		return
	}
	if _, err := uuid.Parse(candidateID); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid candidate id")
		return
	}

	var req shortlistRequest
	_ = decodeJSON(r, &req)
	unlockPrep := true
	if req.UnlockJDPrep != nil {
		unlockPrep = *req.UnlockJDPrep
	}

	ctx := r.Context()
	companyID, err := s.getRecruiterCompanyID(ctx, claims.Subject)
	if err != nil {
		writeErr(w, http.StatusForbidden, "recruiter company not found")
		return
	}
	var vacCompanyID string
	err = s.pool.QueryRow(ctx, `SELECT company_id::text FROM blind_assessment.vacancies WHERE id = $1::uuid`, vacID).Scan(&vacCompanyID)
	if err != nil || vacCompanyID != companyID {
		writeErr(w, http.StatusForbidden, "vacancy does not belong to recruiter company")
		return
	}

	var newStatus string
	err = s.pool.QueryRow(ctx, `
		UPDATE blind_assessment.shortlists
		SET status = CASE WHEN status = 'REVEALED' THEN 'REVEALED' ELSE 'SHORTLISTED' END,
		    jd_prep_unlocked = $3,
		    updated_at = NOW()
		WHERE vacancy_id = $1::uuid AND candidate_id = $2::uuid
		RETURNING status
	`, vacID, candidateID, unlockPrep).Scan(&newStatus)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "candidate not ranked for this vacancy yet; call /rankings first")
			return
		}
		writeErr(w, http.StatusInternalServerError, "shortlist update failed")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"vacancy_id":       vacID,
		"candidate_id":     candidateID,
		"shortlist_status": newStatus,
		"jd_prep_unlocked": unlockPrep,
	})
}

func (s *Server) handleCandidateInvites(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFromContext(r.Context())
	rows, err := s.pool.Query(r.Context(), `
		SELECT sl.vacancy_id::text, v.title, c.name, v.role_track,
		       sl.final_match_score, sl.status, sl.jd_prep_unlocked, sl.updated_at
		FROM blind_assessment.shortlists sl
		JOIN blind_assessment.vacancies v ON v.id = sl.vacancy_id
		JOIN core_identity.companies c ON c.id = v.company_id
		WHERE sl.candidate_id = $1::uuid
		  AND sl.status IN ('SHORTLISTED', 'CANDIDATE_ACCEPTED', 'REVEALED')
		ORDER BY sl.updated_at DESC
	`, claims.Subject)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load invites")
		return
	}
	defer rows.Close()

	invites := []map[string]any{}
	for rows.Next() {
		var vacID, title, compName, track, status string
		var score float64
		var prep bool
		var updatedAt time.Time
		if err := rows.Scan(&vacID, &title, &compName, &track, &score, &status, &prep, &updatedAt); err != nil {
			continue
		}
		invites = append(invites, map[string]any{
			"vacancy_id":        vacID,
			"vacancy_title":     title,
			"company_name":      compName,
			"role_track":        track,
			"final_match_score": score,
			"status":            status,
			"jd_prep_unlocked":  prep,
			"updated_at":        updatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": invites})
}

func (s *Server) handleCandidateConsent(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFromContext(r.Context())
	vacID := r.PathValue("vacancy_id")
	if _, err := uuid.Parse(vacID); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid vacancy id")
		return
	}

	ctx := r.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "transaction failed")
		return
	}
	defer tx.Rollback(ctx)

	var currentStatus, recruiterID string
	err = tx.QueryRow(ctx, `
		SELECT sl.status, c.owner_id::text
		FROM blind_assessment.shortlists sl
		JOIN blind_assessment.vacancies v ON v.id = sl.vacancy_id
		JOIN core_identity.companies c ON c.id = v.company_id
		WHERE sl.vacancy_id = $1::uuid AND sl.candidate_id = $2::uuid
		FOR UPDATE OF sl
	`, vacID, claims.Subject).Scan(&currentStatus, &recruiterID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "shortlist invite not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "consent lookup failed")
		return
	}
	if currentStatus != "SHORTLISTED" && currentStatus != "CANDIDATE_ACCEPTED" && currentStatus != "REVEALED" {
		writeErr(w, http.StatusConflict, fmt.Sprintf("cannot reveal from status %s", currentStatus))
		return
	}

	if currentStatus != "REVEALED" {
		_, err = tx.Exec(ctx, `
			UPDATE blind_assessment.shortlists
			SET status = 'REVEALED', updated_at = NOW()
			WHERE vacancy_id = $1::uuid AND candidate_id = $2::uuid
		`, vacID, claims.Subject)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "failed to update shortlist status")
			return
		}
		auditID := uuid.NewString()
		_, err = tx.Exec(ctx, `
			INSERT INTO core_identity.reveal_audit_log (
				id, vacancy_id, candidate_id, recruiter_id, reveal_reason
			) VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'SHORTLIST_MUTUAL_OPT_IN')
		`, auditID, vacID, claims.Subject, recruiterID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "failed to write reveal audit log")
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to commit consent")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"vacancy_id":       vacID,
		"candidate_id":     claims.Subject,
		"shortlist_status": "REVEALED",
	})
}

func (s *Server) handleRecruiterReveal(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFromContext(r.Context())
	vacID := r.PathValue("vacancy_id")
	candidateID := r.PathValue("candidate_id")
	if _, err := uuid.Parse(vacID); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid vacancy id")
		return
	}
	if _, err := uuid.Parse(candidateID); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid candidate id")
		return
	}

	ctx := r.Context()
	companyID, err := s.getRecruiterCompanyID(ctx, claims.Subject)
	if err != nil {
		writeErr(w, http.StatusForbidden, "recruiter company not found")
		return
	}

	var vacCompanyID, slStatus string
	err = s.pool.QueryRow(ctx, `
		SELECT v.company_id::text, sl.status
		FROM blind_assessment.vacancies v
		JOIN blind_assessment.shortlists sl ON sl.vacancy_id = v.id
		WHERE v.id = $1::uuid AND sl.candidate_id = $2::uuid
	`, vacID, candidateID).Scan(&vacCompanyID, &slStatus)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "shortlist record not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "reveal check failed")
		return
	}
	if vacCompanyID != companyID {
		writeErr(w, http.StatusForbidden, "vacancy belongs to another company")
		return
	}
	if slStatus != "REVEALED" {
		writeErr(w, http.StatusForbidden, "candidate has not consented to identity reveal yet")
		return
	}

	contact, err := s.decryptCandidateContact(ctx, vacID, candidateID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to decrypt candidate contact")
		return
	}
	var publicHandle, auditID string
	_ = s.pool.QueryRow(ctx, `SELECT public_handle FROM core_identity.candidate_pii_vault WHERE user_id = $1::uuid`, candidateID).Scan(&publicHandle)
	_ = s.pool.QueryRow(ctx, `SELECT id::text FROM core_identity.reveal_audit_log WHERE vacancy_id = $1::uuid AND candidate_id = $2::uuid ORDER BY revealed_at DESC LIMIT 1`, vacID, candidateID).Scan(&auditID)

	writeJSON(w, http.StatusOK, map[string]any{
		"candidate_id":  candidateID,
		"public_handle": publicHandle,
		"full_name":     contact.FullName,
		"email":         contact.Email,
		"phone":         contact.Phone,
		"revealed_at":   contact.RevealedAt,
		"audit_log_id":  auditID,
	})
}

// ---------------------------------------------------------------------------
// Internal RPC: Python Scrubber -> Go PII Vault Resume TTL Mirror
// ---------------------------------------------------------------------------

type resumeMetaRequest struct {
	CandidateID    string `json:"candidate_id"`
	RawResumeS3Key string `json:"raw_resume_s3_key"`
}

func (s *Server) handleInternalResumeMeta(w http.ResponseWriter, r *http.Request) {
	var req resumeMetaRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if _, err := uuid.Parse(req.CandidateID); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid candidate_id")
		return
	}
	tag, err := s.pool.Exec(r.Context(), `
		UPDATE core_identity.candidate_pii_vault
		SET raw_resume_s3_key = $2,
		    raw_resume_expires_at = NOW() + make_interval(days => $3),
		    updated_at = NOW()
		WHERE user_id = $1::uuid
	`, req.CandidateID, req.RawResumeS3Key, s.cfg.App.ResumeTTLDays)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "vault update failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"updated":       tag.RowsAffected() > 0,
		"candidate_id":  req.CandidateID,
		"public_handle": vault.DerivePublicHandle(s.cfg.App.HandleHMACSecret, req.CandidateID),
	})
}

func nullIfEmpty(s string) *string {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil
	}
	return &t
}
