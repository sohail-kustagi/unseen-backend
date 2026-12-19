package ranker

import (
	"math"
	"testing"
)

func TestNormalizeWeights(t *testing.T) {
	w, err := NormalizeWeights(map[string]float64{
		"fundamentals":              30,
		"problem_solving_debugging": 35,
		"system_tradeoffs":          20,
		"logic_clarity":             15,
	})
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	sum := w.Fundamentals + w.ProblemSolving + w.SystemTradeoffs + w.LogicClarity
	if math.Abs(sum-1.0) > 1e-9 {
		t.Fatalf("expected sum 1.0, got %f", sum)
	}
}

func TestMustHaveFilterAndAliasMatch(t *testing.T) {
	v := VacancySpec{
		MustHaveSkills:    []string{"Postgres", "FastAPI"},
		NiceToHaveSkills:  []string{"Redis", "Docker"},
		MinVerifiedTotal:  6.0,
		Weights:           Weights{0.25, 0.25, 0.25, 0.25},
		AlphaRubricWeight: 0.65,
	}

	// Missing FastAPI -> excluded
	missing := CandidateSignal{
		CanonicalTotal:  10,
		Scores:          DimensionScores{3, 3, 2, 2},
		ExtractedSkills: []string{"PostgreSQL", "Redis"},
		IntegrityTier:   "CLEAN",
	}
	if _, ok := ComputeHybridScore(missing, v); ok {
		t.Fatal("expected candidate missing FastAPI to be excluded")
	}

	// Postgres alias matches PostgreSQL + both nice-to-haves (+0.03)
	okCand := CandidateSignal{
		CanonicalTotal:   12,
		Scores:           DimensionScores{3, 3, 3, 3},
		ExtractedSkills:  []string{"PostgreSQL", "FastAPI", "Redis", "Docker"},
		VectorSimilarity: 0.80,
		IntegrityTier:    "CLEAN",
	}
	got, ok := ComputeHybridScore(okCand, v)
	if !ok {
		t.Fatal("expected eligible candidate")
	}
	// 0.65*1.0 + 0.35*0.80 + 0.03 = 0.96
	if got.FinalMatchScore != 0.96 {
		t.Fatalf("got %f, want 0.96", got.FinalMatchScore)
	}
}

func TestTier1VsTier3Invariance(t *testing.T) {
	v := VacancySpec{
		MustHaveSkills:    []string{"PostgreSQL", "FastAPI"},
		MinVerifiedTotal:  6.0,
		Weights:           Weights{0.30, 0.35, 0.20, 0.15},
		AlphaRubricWeight: 0.65,
	}
	c1 := CandidateSignal{
		PublicHandle:     "CAND-111111",
		CanonicalTotal:   11,
		Scores:           DimensionScores{3, 3, 2, 3},
		ExtractedSkills:  []string{"PostgreSQL", "FastAPI", "Redis"},
		VectorSimilarity: 0.8421,
		IntegrityTier:    "CLEAN",
	}
	c3 := CandidateSignal{
		PublicHandle:     "CAND-333333",
		CanonicalTotal:   11,
		Scores:           DimensionScores{3, 3, 2, 3},
		ExtractedSkills:  []string{"PostgreSQL", "FastAPI", "Redis"},
		VectorSimilarity: 0.8421,
		IntegrityTier:    "CLEAN",
	}
	s1, ok1 := ComputeHybridScore(c1, v)
	s3, ok3 := ComputeHybridScore(c3, v)
	if !ok1 || !ok3 || s1.FinalMatchScore != s3.FinalMatchScore {
		t.Fatalf("expected identical scores, got %+v vs %+v", s1, s3)
	}
}
