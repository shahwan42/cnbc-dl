// download.go — yt-dlp video download, PDF download, writeResources.
package main

import (
	"fmt"           // fmt.Errorf for error wrapping
	"io"            // io.Copy for streaming file downloads
	"net/http"      // HTTP client for PDF downloads
	"os"            // os.Stat, os.Create, os.Stdout, os.Stderr
	"os/exec"       // exec.Command for invoking yt-dlp
	"path"          // path.Base to extract filename from URL
	"path/filepath" // filepath.Join for OS-aware path building
	"strings"       // strings.Join for resources.txt
)

// ── Constants ─────────────────────────────────────────────────────────────────
// A video file smaller than this is considered incomplete (partial download or error).
const minVideoSize = 1 * 1024 * 1024 // 1 MB in bytes

// ── Download phase ────────────────────────────────────────────────────────────
// runDownloadPhase iterates through lessons in order, creating directories and
// downloading videos, PDFs, and resource lists.
// DownloadSummary aggregates per-course outcomes so the caller can roll them up
// across many courses when running the interactive picker.
type DownloadSummary struct {
	Downloaded int
	Skipped    int
	Failed     int
}

func runDownloadPhase(cfg Config, lessons []LessonInfo, cSlug string) DownloadSummary {
	logf("\nDownloading %d lessons into %s/%s/...", len(lessons), cfg.OutputDir, cSlug)

	var downloaded, skipped, failed int

	for _, info := range lessons {
		dir := lessonDir(cfg.OutputDir, cSlug, info.Slug)

		// os.MkdirAll creates the directory and all parents, like "mkdir -p".
		// 0755: owner=rwx, group=rx, others=rx.
		if err := os.MkdirAll(dir, 0755); err != nil {
			logf("  [%d] ERROR creating dir %s: %v", info.Index, dir, err)
			failed++
			continue
		}

		// ── Video ──
		// Each lesson may have a full video, a summarized video, both, or neither.
		hasAny := info.EmbedURL != "" || info.AltVideoURL != ""
		anyDownloaded := false
		anyFailed := false

		for _, v := range []struct {
			url    string
			suffix string
		}{
			{info.EmbedURL, ""},
			{info.AltVideoURL, "-summarized"},
		} {
			if v.url == "" {
				continue
			}
			err := downloadVideo(cfg, info, dir, v.url, v.suffix)
			if err == nil {
				anyDownloaded = true
			} else if err.Error() != "skipped" {
				logf("  [%d/%d] FAILED video%s: %s — %v", info.Index, len(lessons), v.suffix, info.Slug, err)
				anyFailed = true
			}
		}

		switch {
		case anyFailed:
			failed++
		case anyDownloaded:
			downloaded++
		default:
			skipped++
			if !hasAny {
				logf("  [%d/%d] SKIP: %s", info.Index, len(lessons), info.Slug)
			}
		}

		// ── PDFs ──
		for _, pdfURL := range info.PDFURLs {
			if err := downloadPDF(pdfURL, dir); err != nil {
				logf("  [%d] FAILED pdf %s: %v", info.Index, pdfURL, err)
			}
		}

		// ── Code snippets ──
		for _, snippet := range info.CodeSnippets {
			if err := writeCodeSnippet(snippet, dir); err != nil {
				logf("  [%d] FAILED code %s: %v", info.Index, snippet.Filename, err)
			}
		}

		// ── resources.txt ──
		if len(info.Resources) > 0 {
			if err := writeResources(info, dir); err != nil {
				logf("  [%d] FAILED resources.txt: %v", info.Index, err)
			}
		}
	}

	// ── Per-course summary ──
	logf("\n── %s summary ────────────────────────────────", cSlug)
	logf("  Downloaded : %d", downloaded)
	logf("  Skipped    : %d (already complete or no video)", skipped)
	logf("  Failed     : %d", failed)
	logf("  Output     : %s/%s/", cfg.OutputDir, cSlug)

	return DownloadSummary{
		Downloaded: downloaded,
		Skipped:    skipped,
		Failed:     failed,
	}
}

// downloadVideo downloads one lesson's video using yt-dlp.
// suffix is appended to the slug before ".mp4" (e.g. "-summarized").
// Returns nil on success, error("skipped") if already complete, or a real error.
func downloadVideo(cfg Config, info LessonInfo, dir, embedURL, suffix string) error {
	if embedURL == "" {
		return fmt.Errorf("skipped")
	}

	outPath := filepath.Join(dir, info.Slug+suffix+".mp4")

	// Check if we already have a complete download
	if fi, err := os.Stat(outPath); err == nil && fi.Size() >= minVideoSize {
		return fmt.Errorf("skipped")
	}

	logf("  [%d] Downloading video%s: %s", info.Index, suffix, info.Slug)

	cmd := exec.Command(
		cfg.YtDlpPath,
		"--referer", "https://cloudnativebasecamp.com/",
		"--add-header", "Origin:https://cloudnativebasecamp.com",
		"-o", outPath,
		embedURL,
	)

	// Pipe yt-dlp's stdout and stderr directly to our terminal.
	// Without this, yt-dlp's progress bar would be invisible.
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	// cmd.Run() starts the process AND waits for it to finish.
	// yt-dlp automatically resumes partial downloads if a .part file exists.
	return cmd.Run()
}

// downloadPDF downloads a single PDF file via plain HTTP and saves it to destDir.
// Skips if the file already exists.
func downloadPDF(pdfURL, destDir string) error {
	// path.Base extracts the filename from a URL path.
	// e.g. "https://.../uploads/2023/08/node-01.pdf" → "node-01.pdf"
	filename := path.Base(pdfURL)
	if filename == "" || filename == "." || filename == "/" {
		return fmt.Errorf("cannot derive filename from URL: %s", pdfURL)
	}

	destPath := filepath.Join(destDir, filename)

	// Skip if already downloaded
	if _, err := os.Stat(destPath); err == nil {
		return nil
	}

	logf("    ↳ PDF: %s", filename)

	// http.Get fetches the URL. The response body is a stream — we must close it.
	resp, err := http.Get(pdfURL) // nolint:noctx — PDF download, no timeout needed
	if err != nil {
		return fmt.Errorf("GET %s: %w", pdfURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d for %s", resp.StatusCode, pdfURL)
	}

	// os.Create opens (or creates) a file for writing.
	f, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("create %s: %w", destPath, err)
	}
	defer f.Close()

	// io.Copy streams data from resp.Body to f without loading it all into memory.
	// This is important for large files — don't use ioutil.ReadAll for downloads.
	_, err = io.Copy(f, resp.Body)
	return err
}

// writeCodeSnippet writes a code snippet to its filename in the lesson dir.
// Skips if already exists (idempotent).
func writeCodeSnippet(snippet CodeSnippet, destDir string) error {
	destPath := filepath.Join(destDir, snippet.Filename)
	if _, err := os.Stat(destPath); err == nil {
		return nil
	}
	return os.WriteFile(destPath, []byte(snippet.Code), 0644)
}

// writeResources writes external resource URLs to resources.txt in the lesson dir.
// Overwrites any existing file (idempotent).
func writeResources(info LessonInfo, destDir string) error {
	destPath := filepath.Join(destDir, "resources.txt")
	content := strings.Join(info.Resources, "\n") + "\n"
	return os.WriteFile(destPath, []byte(content), 0644)
}
