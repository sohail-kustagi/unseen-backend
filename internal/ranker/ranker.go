package ranker

import (
	"errors"
	"math"
	"sort"
	"strings"
)

type Weights struct {
	Fundamentals    float64 `json:"fundamentals"`
	ProblemSolving  float64 `json:"problem_solving_debugging"`
	SystemTradeoffs float64 `json:"system_tradeoffs"`
	LogicClarity    float64 `json:"logic_clarity"`
}

type DimensionScores struct {
	Fundamentals    int `json:"fundamentals"`
	ProblemSolving  int `json:"problem_solving_debugging"`
	SystemTradeoffs int `json:"system_tradeoffs"`
	LogicClarity    int `json:"logic_clarity"`
}

type CandidateSignal struct {
	CandidateID      string
	PublicHandle     string
	ScorecardID      string
	Scores           DimensionScores
	CanonicalTotal   int
	ExtractedSkills  []string
	VerifiedSkills   map[string]float64
	VectorSimilarity float64
	IntegrityTier    string
}

type VacancySpec struct {
	MustHaveSkills    []string
	NiceToHaveSkills  []string
	MinVerifiedTotal  float64
	Weights           Weights
	AlphaRubricWeight float64
}

type ScoreBreakdown struct {
	WeightedRubricNorm float64
	VectorSimilarity   float64
	NiceBonus          float64
	FinalMatchScore    float64
	VerifiedMustHaves  []string
}

var skillAliases = map[string]string{
	"postgres":   "postgresql",
	"golang":     "go",
	"tailwind":   "tailwindcss",
	"rest":       "rest apis",
	"rest api":   "rest apis",
	"sklearn":    "scikit-learn",
	"k8s":        "kubernetes",
	"js":         "javascript",
	"ts":         "typescript",
	"py":         "python",
	"fastapi":    "fastapi",
	"postgresql": "postgresql",
}

func CanonicalSkill(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if mapped, ok := skillAliases[s]; ok {
		return mapped
	}
	return s
}

func NormalizeWeights(raw map[string]float64) (Weights, error) {
	if len(raw) == 0 {
		return Weights{
			Fundamentals:    0.30,
			ProblemSolving:  0.35,
			SystemTradeoffs: 0.20,
			LogicClarity:    0.15,
		}, nil
	}
	get := func(keys ...string) float64 {
		for _, k := range keys {
			if v, ok := raw[k]; ok {
				return v
			}
		}
		return 0
	}
	w := Weights{
		Fundamentals:    get("fundamentals"),
		ProblemSolving:  get("problem_solving_debugging", "problem_solving"),
		SystemTradeoffs: get("system_tradeoffs", "tradeoffs"),
		LogicClarity:    get("logic_clarity", "clarity"),
	}
	if w.Fundamentals < 0 || w.ProblemSolving < 0 || w.SystemTradeoffs < 0 || w.LogicClarity < 0 {
		return Weights{}, errors.New("rubric weights must be non-negative")
	}
	sum := w.Fundamentals + w.ProblemSolving + w.SystemTradeoffs + w.LogicClarity
	if sum <= 0 {
		return Weights{}, errors.New("rubric weights must sum to a positive value")
	}
	w.Fundamentals /= sum
	w.ProblemSolving /= sum
	w.SystemTradeoffs /= sum
	w.LogicClarity /= sum
	return w, nil
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

// ComputeHybridScore applies Stage 1 skill gate + Stage 2 deterministic/pgvector hybrid scoring.
// Institutional pedigree, names, GPAs, and raw resume keywords are physically absent from CandidateSignal.
func ComputeHybridScore(c CandidateSignal, v VacancySpec) (ScoreBreakdown, bool) {
	if float64(c.CanonicalTotal) < v.MinVerifiedTotal {
		return ScoreBreakdown{}, false
	}
	if c.IntegrityTier == "FLAGGED_HIGH" {
		return ScoreBreakdown{}, false
	}

	// Build candidate skill set from extracted skills union verified skills (level >= 1.0)
	candSkills := make(map[string]string, len(c.ExtractedSkills)+len(c.VerifiedSkills))
	for _, sk := range c.ExtractedSkills {
		norm := CanonicalSkill(sk)
		if norm != "" {
			candSkills[norm] = sk
		}
	}
	for sk, lvl := range c.VerifiedSkills {
		if lvl >= 1.0 {
			norm := CanonicalSkill(sk)
			if norm != "" {
				candSkills[norm] = sk
			}
		}
	}

	matchedMust := make([]string, 0, len(v.MustHaveSkills))
	for _, mh := range v.MustHaveSkills {
		norm := CanonicalSkill(mh)
		if norm == "" {
			continue
		}
		if _, ok := candSkills[norm]; !ok {
			return ScoreBreakdown{}, false
		}
		matchedMust = append(matchedMust, mh)
	}
	sort.Strings(matchedMust)

	niceHits := 0
	for _, nh := range v.NiceToHaveSkills {
		norm := CanonicalSkill(nh)
		if norm == "" {
			continue
		}
		if _, ok := candSkills[norm]; ok {
			niceHits++
		}
	}

	alpha := v.AlphaRubricWeight
	if alpha <= 0 {
		alpha = 0.65
	}

	rubricNorm := v.Weights.Fundamentals*(float64(c.Scores.Fundamentals)/3.0) +
		v.Weights.ProblemSolving*(float64(c.Scores.ProblemSolving)/3.0) +
		v.Weights.SystemTradeoffs*(float64(c.Scores.SystemTradeoffs)/3.0) +
		v.Weights.LogicClarity*(float64(c.Scores.LogicClarity)/3.0)

	vecSim := math.Max(0.0, math.Min(1.0, c.VectorSimilarity))
	niceBonus := math.Min(0.05, 0.015*float64(niceHits))
	finalScore := math.Min(1.0, alpha*rubricNorm+(1.0-alpha)*vecSim+niceBonus)

	return ScoreBreakdown{
		WeightedRubricNorm: round4(rubricNorm),
		VectorSimilarity:   round4(vecSim),
		NiceBonus:          round4(niceBonus),
		FinalMatchScore:    round4(finalScore),
		VerifiedMustHaves:  matchedMust,
	}, true
}
