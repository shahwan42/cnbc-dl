// artifacts.go — LessonInfo struct and artifacts.json cache load/save logic.
//
// WHY A CACHE?
//   Browser extraction (waiting for Turnstile + CDN iframe) takes 5–25 seconds
//   per lesson. If you interrupt and restart, re-extracting 80+ lessons wastes
//   30+ minutes. artifacts.json persists what we already discovered so the program
//   skips the browser phase for lessons we've already confirmed.
//
//   Lessons whose embedURL is empty are NOT trusted from cache — they may have
//   been a transient Turnstile failure. They are re-extracted on restart.
package main

import (
	"encoding/json" // JSON encode/decode for reading/writing artifacts.json
	"fmt"           // fmt.Errorf for error wrapping
	"os"            // os.ReadFile, os.WriteFile for file I/O
	"path/filepath" // filepath.Join for OS-aware path building
)

// ── Data structures ───────────────────────────────────────────────────────────

// LessonInfo holds everything we know about one lesson.
// Tags like `json:"slug"` tell the JSON encoder/decoder which key name to use.
// Without them, Go would use the field name as-is (e.g. "Slug" instead of "slug").
// CodeSnippet holds a single code block from a lesson's code tab.
type CodeSnippet struct {
	Language string `json:"language"` // Tab label, e.g. "C#", "Python", "C++"
	Filename string `json:"filename"` // e.g. "code-01.cs" — unique within the lesson dir
	Code     string `json:"code"`     // Full source text
}

type LessonInfo struct {
	Index        int           `json:"index"`        // 1-based position in the course
	URL          string        `json:"url"`          // Full lesson page URL
	Slug         string        `json:"slug"`         // Path segment, e.g. "01-prepare-development-environment"
	CacheVersion int           `json:"cacheVersion"` // Schema version; entries below artifactsCacheVersion are re-extracted
	EmbedURL     string        `json:"embedURL"`     // Full video Bunny CDN iframe URL; "" if no video
	AltVideoURL  string        `json:"altVideoURL"`  // Summarized video Bunny CDN iframe URL; "" if none
	HasVideoTab  bool          `json:"hasVideoTab"`  // true if the lesson has a Video tab (even if URLs are empty)
	PDFURLs      []string      `json:"pdfURLs"`      // Direct URLs to downloadable PDF slides
	CodeSnippets []CodeSnippet `json:"codeSnippets"` // Code blocks extracted from Code tabs
	Resources    []string      `json:"resources"`    // External links from lesson content
}

// ── Cache versioning ─────────────────────────────────────────────────────────
// Bump artifactsCacheVersion whenever the extraction schema gains new fields
// that old cache entries won't have. On load, entries with a lower version
// are re-extracted rather than trusted.
const (
	artifactsFile         = "artifacts.json"
	artifactsCacheVersion = 4 // v4: code extraction skips umbrella Code panels only when nested sub-tabs exist (was skipping single-tab Code panels too)
)

// cacheEntryIsComplete returns true if the cached entry was extracted with the
// current schema version and has all mandatory fields populated.
func cacheEntryIsComplete(c LessonInfo) bool {
	if c.CacheVersion < artifactsCacheVersion {
		return false
	}
	// Trust if we confirmed there's no video tab AND we have some content
	if !c.HasVideoTab {
		return len(c.PDFURLs) > 0 || len(c.Resources) > 0 || len(c.CodeSnippets) > 0
	}
	// Video tab present — need at least one video URL
	return c.EmbedURL != "" || c.AltVideoURL != ""
}

// artifactsPath returns the full path to the cache file for a given course.
// e.g. artifactsPath(".", "node-js-from-scratch") → "./node-js-from-scratch/artifacts.json"
func artifactsPath(outputDir, courseSlug string) string {
	return filepath.Join(outputDir, courseSlug, artifactsFile)
}

// ── Load ──────────────────────────────────────────────────────────────────────
// loadArtifacts reads artifacts.json and returns a map from slug → LessonInfo.
// If the file does not exist, it returns an empty map (not an error).
// Other errors (corrupted JSON, permission denied) ARE returned as errors.
func loadArtifacts(path string) (map[string]LessonInfo, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		// No cache yet — normal on first run
		return map[string]LessonInfo{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}

	// JSON arrays unmarshal into a Go slice; we then index by slug for O(1) lookup.
	var lessons []LessonInfo
	if err := json.Unmarshal(data, &lessons); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}

	m := make(map[string]LessonInfo, len(lessons))
	for _, l := range lessons {
		m[l.Slug] = l
	}
	return m, nil
}

// ── Save ──────────────────────────────────────────────────────────────────────
// saveArtifacts writes lessons to artifacts.json as a pretty-printed JSON array.
// It creates the parent directory if needed (using MkdirAll, like "mkdir -p").
func saveArtifacts(path string, lessons []LessonInfo) error {
	// json.MarshalIndent produces human-readable JSON with 2-space indentation.
	// json.Marshal would produce a compact single-line blob — harder to diff.
	data, err := json.MarshalIndent(lessons, "", "  ")
	if err != nil {
		return fmt.Errorf("marshalling artifacts: %w", err)
	}

	// os.MkdirAll creates the full directory path if it doesn't exist.
	// filepath.Dir extracts the directory component from a file path.
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("creating dir for %s: %w", path, err)
	}

	// 0644: owner=rw, group=r, others=r — standard for data files.
	if err := os.WriteFile(path, data, 0644); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}
