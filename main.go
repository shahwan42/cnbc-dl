// main.go — Entry point, flag parsing, and top-level orchestration for cnbc-dl.
//
// USAGE:
//   go build -o cnbc-dl .
//   ./cnbc-dl <course-url> [flags]
//   ./cnbc-dl                       # interactive course picker
//
// FLAGS:
//   --output <dir>     Root directory for downloads (default: current directory)
//   --workers <N>      Parallel browser tabs during extraction (default: 6, max: 10)
//   --cdp-port <port>  Chrome DevTools Protocol port Brave listens on (default: 9222)
//
// EXAMPLE:
//   ./cnbc-dl https://cloudnativebasecamp.com/courses/node-js-from-scratch/
//   ./cnbc-dl   # opens TUI picker
package main

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/chromedp/chromedp"
)

func main() {
	cfg := parseFlags()

	checkDependencies(&cfg)

	// For connectivity probe, use any cloudnativebasecamp URL if no course URL.
	probeURL := cfg.CourseURL
	if probeURL == "" {
		probeURL = courseListURL
	}
	checkInternet(probeURL)

	wsURL := ensureBrowser(cfg.BrowserPath, cfg.CDPPort)
	logf("✓ Browser CDP available: %s", wsURL)

	allocCtx, allocCancel := chromedp.NewRemoteAllocator(context.Background(), wsURL)
	defer allocCancel()

	// ── Branch: explicit URL → single course. No URL → interactive picker. ──
	if cfg.CourseURL != "" {
		s := processCourse(allocCtx, cfg, cfg.CourseURL)
		printAggregate([]courseRun{{cfg.CourseURL, s}})
		exitFromSummary([]courseRun{{cfg.CourseURL, s}})
		return
	}

	// Interactive picker.
	courses, err := scrapeCourseList(allocCtx)
	if err != nil {
		fatalf("%v", err)
	}
	if len(courses) == 0 {
		fatalf("No courses found on %s — page layout may have changed.", courseListURL)
	}
	logf("✓ Found %d courses on courseslist", len(courses))

	selected, err := pickCourses(courses)
	if err != nil {
		fatalf("TUI error: %v", err)
	}
	if len(selected) == 0 {
		logf("No courses selected — exiting.")
		return
	}

	logf("Will download %d course(s) sequentially:", len(selected))
	for i, c := range selected {
		logf("  %d. %s — %s", i+1, c.Title, c.URL)
	}

	var runs []courseRun
	for i, c := range selected {
		logf("\n══════════════════════════════════════════════")
		logf("[%d/%d] %s", i+1, len(selected), c.Title)
		logf("══════════════════════════════════════════════")
		s := processCourse(allocCtx, cfg, c.URL)
		runs = append(runs, courseRun{c.URL, s})
	}

	printAggregate(runs)
	exitFromSummary(runs)
}

type courseRun struct {
	url     string
	summary DownloadSummary
}

func printAggregate(runs []courseRun) {
	if len(runs) <= 1 {
		return
	}
	var d, s, f int
	logf("\n══════════════ Aggregate ════════════════")
	for _, r := range runs {
		logf("  %s — downloaded=%d skipped=%d failed=%d",
			courseSlug(r.url), r.summary.Downloaded, r.summary.Skipped, r.summary.Failed)
		d += r.summary.Downloaded
		s += r.summary.Skipped
		f += r.summary.Failed
	}
	logf("─────────────────────────────────────────")
	logf("  TOTAL Downloaded : %d", d)
	logf("  TOTAL Skipped    : %d", s)
	logf("  TOTAL Failed     : %d", f)
}

func exitFromSummary(runs []courseRun) {
	for _, r := range runs {
		if r.summary.Failed > 0 {
			os.Exit(2)
		}
	}
}

// processCourse runs the full extraction + download pipeline for one course URL
// using the shared CDP allocator. Returns the per-course summary.
func processCourse(allocCtx context.Context, cfg Config, courseURL string) DownloadSummary {
	cfg.CourseURL = courseURL

	lessons := scrapeAndValidate(allocCtx, cfg)
	logf("✓ Found %d lessons", len(lessons))

	cSlug := courseSlug(courseURL)
	aPath := artifactsPath(cfg.OutputDir, cSlug)

	cache, err := loadArtifacts(aPath)
	if err != nil {
		logf("WARNING: could not load artifacts cache (%v) — re-extracting all lessons", err)
		cache = map[string]LessonInfo{}
	} else if len(cache) > 0 {
		logf("✓ Loaded artifacts cache: %d entries from %s", len(cache), aPath)
	}

	var toExtract []LessonInfo
	var fromCache []LessonInfo

	for i, l := range lessons {
		if cached, ok := cache[l.Slug]; ok && cacheEntryIsComplete(cached) {
			cached.Index = i + 1
			fromCache = append(fromCache, cached)
		} else {
			toExtract = append(toExtract, l)
		}
	}

	if len(fromCache) > 0 {
		logf("  %d lessons loaded from cache (skipping browser extraction)", len(fromCache))
	}

	var extracted []LessonInfo
	if len(toExtract) > 0 {
		logf("Extracting resources from %d lessons (%d parallel tabs)...", len(toExtract), cfg.Workers)
		extracted = runExtractionPhase(allocCtx, toExtract, cfg.Workers)
	}

	merged := make(map[string]LessonInfo, len(lessons))
	for _, l := range fromCache {
		merged[l.Slug] = l
	}
	for _, l := range extracted {
		prev, hadPrev := cache[l.Slug]
		if hadPrev {
			if l.EmbedURL == "" && prev.EmbedURL != "" {
				l.EmbedURL = prev.EmbedURL
			}
			if l.AltVideoURL == "" && prev.AltVideoURL != "" {
				l.AltVideoURL = prev.AltVideoURL
			}
			if len(l.PDFURLs) == 0 && len(prev.PDFURLs) > 0 {
				l.PDFURLs = prev.PDFURLs
			}
			if len(l.CodeSnippets) == 0 && len(prev.CodeSnippets) > 0 {
				l.CodeSnippets = prev.CodeSnippets
			}
			if len(l.Resources) == 0 && len(prev.Resources) > 0 {
				l.Resources = prev.Resources
			}
			if !l.HasVideoTab && prev.HasVideoTab {
				l.HasVideoTab = prev.HasVideoTab
			}
		}
		merged[l.Slug] = l
	}

	allLessons := make([]LessonInfo, 0, len(lessons))
	for i, l := range lessons {
		if info, ok := merged[l.Slug]; ok {
			info.Index = i + 1
			allLessons = append(allLessons, info)
		} else {
			allLessons = append(allLessons, l)
		}
	}

	if err := saveArtifacts(aPath, allLessons); err != nil {
		logf("WARNING: could not save artifacts cache: %v", err)
	} else {
		logf("✓ Artifacts cache written: %s", aPath)
	}

	return runDownloadPhase(cfg, allLessons, cSlug)
}

// ── Helper functions ──────────────────────────────────────────────────────────

func lessonSlug(lessonURL string) string {
	return path.Base(path.Clean(lessonURL))
}

func courseSlug(courseURL string) string {
	return path.Base(path.Clean(courseURL))
}

func lessonDir(outputDir, cSlug, lSlug string) string {
	return filepath.Join(outputDir, cSlug, lSlug)
}

func logf(format string, args ...any) {
	ts := time.Now().Format("15:04:05")
	fmt.Printf("[%s] %s\n", ts, fmt.Sprintf(format, args...))
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "\n[ERROR] %s\n\n", fmt.Sprintf(format, args...))
	os.Exit(1)
}
