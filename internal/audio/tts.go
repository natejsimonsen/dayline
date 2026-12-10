package audio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// TTS turns text into speech through an OpenAI-style /v1/audio/speech API,
// such as Kokoro-FastAPI on your own network, or OpenAI itself with a key.
type TTS struct {
	url, key, model, voice string
	client                 *http.Client
}

// NewTTS returns nil if url is empty, which turns reading aloud off.
func NewTTS(url, key, model, voice string) *TTS {
	if url == "" {
		return nil
	}
	return &TTS{strings.TrimRight(url, "/"), key, model, voice, &http.Client{Timeout: 5 * time.Minute}}
}

// errEngine is trouble with the voice model rather than with an article.
type errEngine struct{ error }

// Speak returns text read aloud, as MP3.
func (t *TTS) Speak(ctx context.Context, text string) ([]byte, error) {
	body, err := json.Marshal(map[string]any{"model": t.model, "voice": t.voice, "input": text, "response_format": "mp3", "speed": 1})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", t.url+"/v1/audio/speech", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if t.key != "" {
		req.Header.Set("Authorization", "Bearer "+t.key)
	}
	res, err := t.client.Do(req)
	if err != nil {
		return nil, errEngine{fmt.Errorf("can't reach the voice model: %w", err)}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return nil, errEngine{err}
	}
	if res.StatusCode != http.StatusOK {
		err := fmt.Errorf("the voice model answered %s: %.200s", res.Status, data)
		if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests {
			return nil, errEngine{err}
		}
		return nil, err
	}
	return data, nil
}

func isEngine(err error) bool {
	var e errEngine
	return errors.As(err, &e)
}
