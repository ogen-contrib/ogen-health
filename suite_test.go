package ogenhealth_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestHealth(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "ogenhealth Suite")
}

// logCapture is a concurrency-safe buffer wrapping slog.JSONHandler so tests
// verify real slog attribute serialization and duplicate-key absence.
type logCapture struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	levelVar *slog.LevelVar
	logger   *slog.Logger
}

func newLogCapture() *logCapture {
	lv := &slog.LevelVar{}
	lv.Set(slog.LevelDebug - 8)
	c := &logCapture{
		levelVar: lv,
	}
	handler := slog.NewJSONHandler(&lockedWriter{mu: &c.mu, w: &c.buf}, &slog.HandlerOptions{
		Level: lv,
	})
	c.logger = slog.New(handler)
	return c
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (lw *lockedWriter) Write(p []byte) (int, error) {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	return lw.w.Write(p)
}

func (c *logCapture) Logger() *slog.Logger {
	return c.logger
}

func (c *logCapture) SetLevel(level slog.Level) {
	c.levelVar.Set(level)
}

func (c *logCapture) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf.Reset()
}

func (c *logCapture) Entries() []map[string]any {
	c.mu.Lock()
	raw := c.buf.String()
	c.mu.Unlock()

	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	lines := strings.Split(trimmed, "\n")
	entries := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		assertNoDuplicateJSONKeys([]byte(line))
		var m map[string]any
		Expect(json.Unmarshal([]byte(line), &m)).To(Succeed())
		entries = append(entries, m)
	}
	return entries
}

func assertNoDuplicateJSONKeys(data []byte) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	Expect(err).NotTo(HaveOccurred())
	Expect(tok).To(Equal(json.Delim('{')))
	checkObjectTokens(dec, "")
}

func checkObjectTokens(dec *json.Decoder, path string) {
	seen := make(map[string]struct{})
	for dec.More() {
		keyTok, err := dec.Token()
		Expect(err).NotTo(HaveOccurred())
		key, ok := keyTok.(string)
		Expect(ok).To(BeTrue())

		fullKey := key
		if path != "" {
			fullKey = path + "." + key
		}
		_, duplicate := seen[key]
		Expect(duplicate).To(BeFalse(), fmt.Sprintf("duplicate JSON log key %q", fullKey))
		seen[key] = struct{}{}

		checkValueToken(dec, fullKey)
	}
	endTok, err := dec.Token()
	Expect(err).NotTo(HaveOccurred())
	Expect(endTok).To(Equal(json.Delim('}')))
}

func checkArrayTokens(dec *json.Decoder, path string) {
	for dec.More() {
		checkValueToken(dec, path+"[]")
	}
	endTok, err := dec.Token()
	Expect(err).NotTo(HaveOccurred())
	Expect(endTok).To(Equal(json.Delim(']')))
}

func checkValueToken(dec *json.Decoder, path string) {
	tok, err := dec.Token()
	Expect(err).NotTo(HaveOccurred())
	if delim, ok := tok.(json.Delim); ok {
		switch delim {
		case '{':
			checkObjectTokens(dec, path)
		case '[':
			checkArrayTokens(dec, path)
		}
	}
}
