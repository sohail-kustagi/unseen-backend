package embedclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Embedder interface {
	EmbedJD(ctx context.Context, text string) ([]float32, string, error)
}

type HTTPEmbedder struct {
	baseURL string
	client  *http.Client
}

func NewHTTPEmbedder(baseURL string) *HTTPEmbedder {
	return &HTTPEmbedder{
		baseURL: strings.TrimRight(baseURL, "/"),
		client:  &http.Client{Timeout: 15 * time.Second},
	}
}

type embedRequest struct {
	Texts     []string `json:"texts"`
	InputType string   `json:"input_type"`
}

type embedResponse struct {
	Embeddings       [][]float32 `json:"embeddings"`
	Dimension        int         `json:"dimension"`
	EmbeddingVersion string      `json:"embedding_version"`
}

func (e *HTTPEmbedder) EmbedJD(ctx context.Context, text string) ([]float32, string, error) {
	body, err := json.Marshal(embedRequest{Texts: []string{text}, InputType: "jd"})
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.baseURL+"/internal/v1/embed", bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("embed service request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("embed service returned HTTP %d: %s", resp.StatusCode, string(respBytes))
	}

	var parsed embedResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, "", fmt.Errorf("decode embed response: %w", err)
	}
	if len(parsed.Embeddings) != 1 || len(parsed.Embeddings[0]) == 0 {
		return nil, "", fmt.Errorf("embed service returned empty embeddings")
	}
	return parsed.Embeddings[0], parsed.EmbeddingVersion, nil
}

// FormatPgVector encodes a float32 slice as a pgvector text literal "[x1,x2,...]".
func FormatPgVector(vec []float32) string {
	var b strings.Builder
	b.Grow(len(vec) * 11)
	b.WriteByte('[')
	for i, v := range vec {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%.7f", v)
	}
	b.WriteByte(']')
	return b.String()
}
