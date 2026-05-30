// browser.go — All chromedp/CDP logic: ensureBrowser, scrapeAndValidate,
// runExtractionPhase, extractLessonData, extractionWorker.
package main

import (
	"context"       // Context carries deadlines/cancellation across API boundaries
	"encoding/json" // JSON decode for page vars extracted via JS
	"errors"        // errors.Is for structured error checking
	"fmt"           // fmt.Errorf, fmt.Sprintf for errors and formatting
	"log"           // log.Printf for the chromedp log filter
	"net/http"      // HTTP client for CDP probe
	"os"            // os.Stat for browser binary detection
	"os/exec"       // exec.Command for launching/killing the browser
	"path/filepath"
	"sort"    // sort.Slice to restore lesson order after parallel extraction
	"strings" // strings.Contains for log filtering
	"sync"    // sync.WaitGroup for worker coordination
	"time"    // time.Sleep, time.Second for timeouts

	// chromedp: Go library for controlling Chromium-based browsers via CDP.
	// Docs: https://pkg.go.dev/github.com/chromedp/chromedp
	"github.com/chromedp/chromedp"
)

// ── Constants ─────────────────────────────────────────────────────────────────
const (
	// Total budget per lesson covers the worst case: choice-mode lessons make
	// two navigations (full + alt), each with its own Turnstile wait.
	// Budget per nav: nav (~3s) + Turnstile (~14s) + iframe poll (~10s) ≈ 30s.
	// Two of those + PDF + code extraction → 120s is comfortable headroom.
	extractionTimeout = 120 * time.Second

	// How long to poll for the Turnstile token after navigation completes.
	// Must be less than extractionTimeout minus navigation time.
	turnstileTimeout = 35 * time.Second
)

// browserCandidate is one chromium-based browser we know how to launch.
// The flag --remote-debugging-port is universal across chromium, so any of
// these works once installed.
type browserCandidate struct {
	Name string // Human-friendly name for prompts ("Brave Browser")
	Path string // Absolute path to the executable on macOS
}

var candidateBrowsers = []browserCandidate{
	{"Brave Browser", `/Applications/Brave Browser.app/Contents/MacOS/Brave Browser`},
	{"Google Chrome", `/Applications/Google Chrome.app/Contents/MacOS/Google Chrome`},
	{"Chromium", `/Applications/Chromium.app/Contents/MacOS/Chromium`},
	{"Microsoft Edge", `/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge`},
	{"Arc", `/Applications/Arc.app/Contents/MacOS/Arc`},
}

// candidateBrowserPaths returns just the paths from candidateBrowsers (for
// error messages).
func candidateBrowserPaths() []string {
	out := make([]string, len(candidateBrowsers))
	for i, b := range candidateBrowsers {
		out[i] = b.Path
	}
	return out
}

// detectBrowsers returns every candidate that exists on disk, in candidate order.
func detectBrowsers() []browserCandidate {
	var out []browserCandidate
	for _, c := range candidateBrowsers {
		if _, err := os.Stat(c.Path); err == nil {
			out = append(out, c)
		}
	}
	return out
}

// browserProcessName extracts the process name macOS uses for the binary
// (the filename, e.g. "Brave Browser"). Used by pkill -x.
func browserProcessName(binary string) string {
	return filepath.Base(binary)
}

// browserProfileDir returns the persistent --user-data-dir path. Login
// cookies live here so the user only signs in once.
func browserProfileDir() string {
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "cnbc-dl", "browser-profile")
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, "Library", "Application Support", "cnbc-dl", "browser-profile")
	}
	return filepath.Join(os.TempDir(), "cnbc-dl-browser-profile")
}

// ── Browser CDP management ────────────────────────────────────────────────────
// ensureBrowser checks if a chromium browser is already listening for CDP
// connections on the given port. If not, it launches the configured browser
// with --remote-debugging-port and a persistent profile directory.
// Returns the CDP HTTP endpoint URL (e.g. "http://127.0.0.1:9222").
func ensureBrowser(binary string, port int) string {
	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)

	logf("Checking CDP on port %d...", port)
	if ws := probeCDP(endpoint); ws != "" {
		logf("  ✓ CDP already reachable — using existing browser")
		return endpoint
	}

	procName := browserProcessName(binary)
	profileDir := browserProfileDir()
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		fatalf("Failed to create profile dir %s: %v", profileDir, err)
	}

	logf("  CDP not available. Launching %q with --remote-debugging-port=%d...", procName, port)
	logf("  Profile dir: %s", profileDir)

	// macOS quirk: if the browser is already running without --remote-debugging-port,
	// relaunching it just opens a new window in the existing process — the new
	// flag is ignored. Kill any matching process first.
	_ = exec.Command("pkill", "-x", procName).Run()
	time.Sleep(2 * time.Second)

	launchCmd := exec.Command(
		binary,
		fmt.Sprintf("--remote-debugging-port=%d", port),
		fmt.Sprintf("--user-data-dir=%s", profileDir),
		"--no-first-run",
		"--no-default-browser-check",
	)
	if err := launchCmd.Start(); err != nil {
		fatalf("Failed to launch %s: %v", binary, err)
	}

	logf("  Waiting for browser to start...")
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		if ws := probeCDP(endpoint); ws != "" {
			logf("  ✓ CDP ready")
			return endpoint
		}
	}

	fatalf(`Browser did not start with CDP in time.

Manual steps:
  1. Fully quit %q (Cmd+Q or: pkill -x %q)
  2. Run: "%s" --remote-debugging-port=%d --user-data-dir=%q &
  3. Log in to %s
  4. Re-run this program`, procName, procName, binary, port, profileDir, "cloudnativebasecamp.com")
	return "" // unreachable
}

// probeCDP tries to reach the /json/version endpoint of a running browser.
// Returns the endpoint string if successful, "" if not reachable.
func probeCDP(endpoint string) string {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(endpoint + "/json/version")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode == 200 {
		return endpoint
	}
	return ""
}

// ── chromedp log filter ───────────────────────────────────────────────────────
// chromedpLogOpt returns a chromedp ContextOption that suppresses the noisy
// "*dom.EventAdoptedStyleSheetsModified" log messages chromedp emits on every
// page load. These fill the terminal without providing actionable information.
//
// chromedp.WithLogf takes a printf-style function and calls it for every
// internal log line. We pass it through only when it doesn't mention
// "AdoptedStyleSheets".
func chromedpLogOpt() chromedp.ContextOption {
	return chromedp.WithLogf(func(s string, i ...interface{}) {
		if !strings.Contains(fmt.Sprintf(s, i...), "AdoptedStyleSheets") {
			log.Printf(s, i...)
		}
	})
}

// ── Login check + lesson scraping ────────────────────────────────────────────
// scrapeAndValidate opens a CDP tab, navigates to the course page,
// verifies the user is logged in, then extracts the full lesson list.
// allocCtx is the shared allocator context created in main() — do NOT cancel it here.
func scrapeAndValidate(allocCtx context.Context, cfg Config) []LessonInfo {
	logf("Connecting to Brave and scraping course page...")

	// chromedp.NewContext opens a NEW browser tab inside the existing browser.
	// allocCtx is shared — canceling tabCtx only closes this tab, not the allocator.
	tabCtx, tabCancel := chromedp.NewContext(allocCtx, chromedpLogOpt())
	defer tabCancel()

	// ── Login check ──
	var bodyClass string
	err := chromedp.Run(tabCtx,
		chromedp.Navigate(cfg.CourseURL),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`document.body.className`, &bodyClass),
	)
	if err != nil {
		fatalf("Failed to load course page: %v", err)
	}

	if !strings.Contains(bodyClass, "logged-in") {
		notLoggedInExit(cfg.CourseURL)
	}
	logf("  ✓ Logged in")

	// ── Lesson list ──
	var lessonURLs []string
	err = chromedp.Run(tabCtx,
		chromedp.WaitVisible(".ld-item-list", chromedp.ByQuery),
		chromedp.Evaluate(`
			Array.from(document.querySelectorAll('a[href*="/lessons/"]'))
				.map(a => a.href)
				.filter((u, i, arr) => arr.indexOf(u) === i)
		`, &lessonURLs),
	)
	if err != nil {
		fatalf("Failed to scrape lesson list: %v", err)
	}
	if len(lessonURLs) == 0 {
		fatalf("No lessons found on %s\nAre you on the correct course page?", cfg.CourseURL)
	}

	// Convert URL strings to LessonInfo structs
	lessons := make([]LessonInfo, len(lessonURLs))
	for i, u := range lessonURLs {
		lessons[i] = LessonInfo{
			Index: i + 1,
			URL:   u,
			Slug:  lessonSlug(u),
		}
	}
	return lessons
}

// ── Extraction phase ──────────────────────────────────────────────────────────
// runExtractionPhase distributes lessons across N worker goroutines.
// Each worker owns one persistent browser tab and processes lessons sequentially.
// Results arrive out of order and are sorted by Index before returning.
// allocCtx is the shared allocator from main() — workers create tabs from it.
func runExtractionPhase(allocCtx context.Context, lessons []LessonInfo, workers int) []LessonInfo {

	// ── Channel setup ─────────────────────────────────────────────────────────
	// Buffered channels: sized to len(lessons) so senders never block.
	jobs := make(chan LessonInfo, len(lessons))
	results := make(chan LessonInfo, len(lessons))

	// ── WaitGroup ─────────────────────────────────────────────────────────────
	// sync.WaitGroup is a counter. Add(N) increments it, Done() decrements,
	// Wait() blocks until it reaches zero.
	var wg sync.WaitGroup

	// ── Start workers ─────────────────────────────────────────────────────────
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go extractionWorker(i+1, allocCtx, jobs, results, &wg)
	}

	// ── Fill jobs channel ─────────────────────────────────────────────────────
	for _, l := range lessons {
		jobs <- l
	}
	close(jobs) // signals workers that no more items will arrive

	// ── Close results when all workers finish ─────────────────────────────────
	go func() {
		wg.Wait()
		close(results)
	}()

	// ── Collect results ───────────────────────────────────────────────────────
	var out []LessonInfo
	for info := range results {
		switch {
		case info.EmbedURL != "" && info.AltVideoURL != "":
			logf("  [%d/%d] ✓ %s (full + summarized)", info.Index, len(lessons), info.Slug)
		case info.EmbedURL != "" || info.AltVideoURL != "":
			logf("  [%d/%d] ✓ %s", info.Index, len(lessons), info.Slug)
		case info.HasVideoTab:
			logf("  [%d/%d] — %s (video tab present but URL empty — Turnstile failed?)", info.Index, len(lessons), info.Slug)
		default:
			logf("  [%d/%d] — %s (no video tab)", info.Index, len(lessons), info.Slug)
		}
		out = append(out, info)
	}

	// Results arrive out of order; sort by Index to restore lesson order.
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}

// extractionWorker is run as a goroutine. It owns one CDP tab for its lifetime.
// It reads lessons from the jobs channel, extracts resources, and sends to results.
//
// Parameters:
//   - id:       worker number (for logging only)
//   - allocCtx: shared allocator context (do NOT cancel this — it's shared)
//   - jobs:     receive-only channel of lessons to process
//   - results:  send-only channel to send completed lessons
//   - wg:       WaitGroup pointer — we call wg.Done() when we exit
func extractionWorker(
	id int,
	allocCtx context.Context,
	jobs <-chan LessonInfo,
	results chan<- LessonInfo,
	wg *sync.WaitGroup,
) {
	defer wg.Done()

	// Each worker creates ONE tab that persists for all its lessons.
	// Run a no-op to force the browser connection to initialise — Browser field on
	// the context is nil until the first chromedp.Run triggers initContextBrowser.
	tabCtx, tabCancel := chromedp.NewContext(allocCtx, chromedpLogOpt())
	defer tabCancel()
	_ = chromedp.Run(tabCtx) // initialises tabCtx.Browser without opening a new tab

	// Process each lesson with its own short-lived tab.
	// We open a new tab per lesson because chromedp propagates context cancellation
	// upward — a timeout on one lesson would kill the persistent tab and break all
	// subsequent lessons on this worker. Tabs are cheap; correctness is not.
	for info := range jobs {
		// Always open a fresh child tab from this worker's tabCtx. We used to
		// reuse a user-open tab matching info.URL, but that proved fragile:
		// any tab the user closed or that crashed mid-run took the worker's
		// whole tabCtx down with it, cascading every queued lesson into
		// "context canceled" errors.
		lessonTabCtx, lessonTabCancel := chromedp.NewContext(tabCtx)

		updated, err := extractLessonData(lessonTabCtx, info)
		lessonTabCancel()

		if err != nil {
			logf("  [worker %d] ERROR on %s: %v", id, info.Slug, err)
			updated = info
		}
		results <- updated
	}
}

// extractLessonData navigates to a lesson URL and extracts:
//   - The Bunny CDN embed URL (from the Turnstile-protected AJAX response)
//   - PDF slide URLs (from PDF Embedder anchor tags)
//   - External resource links (GitHub, docs, etc.)
//
// Turnstile protection: the video iframe is NOT in the initial HTML.
// JavaScript on the page fires the Cloudflare challenge, gets a token,
// then POSTs to wp-admin/admin-ajax.php which returns the iframe HTML.
// Lessons may have a single video, two videos (full + summarized), or no video.
//
// If both URLs come back empty on the first attempt, the function retries once
// to handle transient Turnstile failures.
func extractLessonData(tabCtx context.Context, info LessonInfo) (LessonInfo, error) {
	// Total budget: navigation + Turnstile + AJAX + PDF click + code extraction.
	lessonCtx, cancel := context.WithTimeout(tabCtx, extractionTimeout+15*time.Second)
	defer cancel()

	urls, err := extractVideoURLs(lessonCtx, info.URL)
	if err != nil && !isTimeoutError(err) {
		return info, fmt.Errorf("navigation error for %s: %w", info.Slug, err)
	}

	// Retry once if the page has a Video tab but Turnstile didn't resolve.
	if urls.hasVideoTab && urls.full == "" && urls.alt == "" {
		logf("  [retry] empty embedURL on first attempt for %s, retrying...", info.Slug)
		urls, err = extractVideoURLs(lessonCtx, info.URL)
		if err != nil && !isTimeoutError(err) {
			return info, fmt.Errorf("retry navigation error for %s: %w", info.Slug, err)
		}
	}

	// All remaining extraction runs on the same tab/context that navigated the lesson.
	pageCtx, pageCancel := context.WithTimeout(lessonCtx, 15*time.Second)
	defer pageCancel()

	// ── PDF: click Slide tab to trigger lazy PDF.js load, then read from perf API ──
	var pdfURLs []string
	var hasSlideTab bool
	_ = chromedp.Run(pageCtx, chromedp.Evaluate(`!!document.querySelector('#tab-slide.kt-title-item')`, &hasSlideTab))
	if hasSlideTab {
		_ = chromedp.Run(pageCtx,
			chromedp.Click(`#tab-slide a`, chromedp.ByQuery),
			chromedp.Sleep(2*time.Second),
		)
		var pdfJSON string
		_ = chromedp.Run(pageCtx, chromedp.Evaluate(`
			JSON.stringify(
				Array.from(new Set(
					window.performance.getEntriesByType("resource")
						.map(r => r.name)
						.filter(u => u.endsWith(".pdf"))
				))
			)
		`, &pdfJSON))
		if pdfJSON != "" && pdfJSON != "[]" {
			_ = json.Unmarshal([]byte(pdfJSON), &pdfURLs)
		}
	}

	// ── Code snippets: extract from language sub-tabs (C#, Python, C++, etc.) ──
	// The Code tab contains nested language sub-tabs; each sub-tab panel has
	// one or more .wp-block-kevinbatdorf-code-block-pro elements.
	// We skip the umbrella "Code" panel ONLY if it contains nested language
	// sub-tabs (the algo course pattern: Code > [C#|Python|C++]). Lessons
	// where "Code" is a single tab with the blocks directly inside (the
	// node-js pattern) must NOT be skipped.
	var codeSnippets []CodeSnippet
	var codeJSON string
	_ = chromedp.Run(pageCtx, chromedp.Evaluate(`(function(){
		// Walk the top-level tab group only. A panel that itself contains a
		// nested .kt-title-item is the umbrella variant and is handled by its
		// children, not itself.
		var tabLabels = Array.from(document.querySelectorAll(".kt-title-item span.kt-title-text"))
			.map(function(s){ return s.textContent.trim(); });
		var panels = Array.from(document.querySelectorAll(".kt-tab-inner-content"));
		var out = [];
		var counters = {};
		panels.forEach(function(panel, idx) {
			var label = tabLabels[idx] || "";
			// If this panel hosts its own nested tab strip, its blocks live in
			// the nested panels — those panels are themselves siblings in the
			// .kt-tab-inner-content list and will be visited separately.
			if (panel.querySelector(".kt-title-item")) return;
			var blocks = panel.querySelectorAll(".wp-block-kevinbatdorf-code-block-pro");
			if (blocks.length === 0) return;
			blocks.forEach(function(block) {
				var codeEl = block.querySelector("code");
				if (!codeEl) return;
				counters[label] = (counters[label] || 0) + 1;
				out.push({language: label, blockIndex: counters[label], code: codeEl.textContent});
			});
		});
		return JSON.stringify(out);
	})()`, &codeJSON))
	if codeJSON != "" && codeJSON != "[]" && codeJSON != "null" {
		type rawSnippet struct {
			Language   string `json:"language"`
			BlockIndex int    `json:"blockIndex"`
			Code       string `json:"code"`
		}
		var raw []rawSnippet
		if err2 := json.Unmarshal([]byte(codeJSON), &raw); err2 == nil {
			// Count blocks per language to decide whether to include a suffix index.
			countPerLang := map[string]int{}
			for _, r := range raw {
				countPerLang[r.Language]++
			}
			seenPerLang := map[string]int{}
			for _, r := range raw {
				ext := langExtension(r.Language)
				langSlug := strings.NewReplacer("#", "sharp", "+", "p", " ", "-").Replace(strings.ToLower(r.Language))
				seenPerLang[r.Language]++
				var filename string
				if countPerLang[r.Language] == 1 {
					filename = fmt.Sprintf("code-%s.%s", langSlug, ext)
				} else {
					filename = fmt.Sprintf("code-%s-%d.%s", langSlug, seenPerLang[r.Language], ext)
				}
				codeSnippets = append(codeSnippets, CodeSnippet{
					Language: r.Language,
					Filename: filename,
					Code:     r.Code,
				})
			}
		}
	}

	// ── External resource links ──
	var resourceURLs []string
	_ = chromedp.Run(pageCtx, chromedp.Evaluate(`
		Array.from(
			document.querySelectorAll('.kt-tab-inner-content-inner a[href^="http"]')
		)
		.map(a => a.href)
		.filter(u => !u.includes('cloudnativebasecamp.com'))
	`, &resourceURLs))

	info.EmbedURL = urls.full
	info.AltVideoURL = urls.alt
	info.HasVideoTab = urls.hasVideoTab
	info.PDFURLs = pdfURLs
	info.CodeSnippets = codeSnippets
	info.Resources = resourceURLs
	info.CacheVersion = artifactsCacheVersion
	return info, nil
}

// langExtension maps a tab label to a source file extension.
func langExtension(label string) string {
	switch strings.ToLower(label) {
	case "c#", "csharp":
		return "cs"
	case "python":
		return "py"
	case "c++", "cpp":
		return "cpp"
	case "java":
		return "java"
	case "go":
		return "go"
	case "javascript", "js":
		return "js"
	case "typescript", "ts":
		return "ts"
	case "rust":
		return "rs"
	default:
		return "txt"
	}
}

// videoURLs holds the results of extracting video URLs from a lesson page.
type videoURLs struct {
	full        string // Full video Bunny CDN iframe URL (videoIdDefault)
	alt         string // Summarized video Bunny CDN iframe URL (videoIdAlt)
	hasVideoTab bool   // true if the lesson page has a Video tab at all
}

// extractVideoURLs navigates to lessonURL, waits for the Turnstile challenge
// to complete, then returns the Bunny CDN iframe URL(s) the page itself loaded.
//
// As of late-2025 the site no longer exposes raw video IDs we can POST to
// admin-ajax.php — `videoIdDefault` / `videoIdAlt` in the inline script may be
// empty, and the Turnstile token is single-use (the page's own
// DOMContentLoaded handler spends it). So we let the page do the AJAX call and
// scrape the resulting iframe out of `.video-container` instead.
//
// Two flows exist:
//   - Auto-load (most node-js lessons): the page calls loadVideoFromBackend()
//     itself and the iframe appears in .video-container shortly after Turnstile
//     resolves. We just wait and read the src.
//   - Choice mode (algo, lessons with both videoIdDefault + videoIdAlt set):
//     the page renders #btn-load-full and #btn-load-alt and waits for the
//     user. We click full, capture the iframe, navigate again, click alt,
//     capture again. Each Turnstile token is single-use so re-navigation is
//     mandatory between the two clicks.
func extractVideoURLs(lessonCtx context.Context, lessonURL string) (videoURLs, error) {
	full, hasTab, choiceMode, err := extractOneVideo(lessonCtx, lessonURL, "")
	if err != nil {
		return videoURLs{hasVideoTab: hasTab}, err
	}
	if !hasTab {
		return videoURLs{hasVideoTab: false}, nil
	}
	if !choiceMode {
		// Auto-load: page picked the default video itself; no alt exists.
		return videoURLs{full: full, hasVideoTab: true}, nil
	}
	// Choice mode: first call clicked the Full button. Re-navigate and click Alt.
	alt, _, _, err := extractOneVideo(lessonCtx, lessonURL, "alt")
	if err != nil {
		// Got the full URL at least — return what we have.
		return videoURLs{full: full, hasVideoTab: true}, nil
	}
	return videoURLs{full: full, alt: alt, hasVideoTab: true}, nil
}

// extractOneVideo navigates to lessonURL, waits for Turnstile, and returns the
// iframe URL the page loads. variant selects which button to click in choice
// mode: "" or "full" → btn-load-full, "alt" → btn-load-alt. Auto-load lessons
// ignore variant. Returns (iframeSrc, hasVideoTab, choiceMode, error).
func extractOneVideo(lessonCtx context.Context, lessonURL, variant string) (string, bool, bool, error) {
	if err := chromedp.Run(lessonCtx,
		chromedp.Navigate(lessonURL),
		chromedp.WaitReady("body", chromedp.ByQuery),
	); err != nil {
		return "", false, false, fmt.Errorf("navigate %s: %w", lessonURL, err)
	}

	var hasVideoTab bool
	_ = chromedp.Run(lessonCtx, chromedp.Evaluate(
		`!!document.querySelector('#tab-video.kt-title-item, .video-container')`,
		&hasVideoTab,
	))
	if !hasVideoTab {
		return "", false, false, nil
	}

	// Poll until Turnstile completes (hidden input gets a non-empty value).
	var token string
	err := chromedp.Run(lessonCtx,
		chromedp.Poll(
			`(document.querySelector('input[name="cf-turnstile-response"]') || {value:""}).value`,
			&token,
			chromedp.WithPollingInterval(500*time.Millisecond),
			chromedp.WithPollingTimeout(turnstileTimeout),
		),
	)
	if err != nil || token == "" {
		return "", true, false, nil
	}

	// Wait briefly for either: the auto-loaded iframe to appear in
	// .video-container, OR the choice-mode buttons to be rendered. Whichever
	// comes first decides which branch we take.
	var state string
	_ = chromedp.Run(lessonCtx, chromedp.Poll(
		`(function(){
			if (document.querySelector('.video-container iframe[src*="mediadelivery"]')) return "iframe";
			if (document.getElementById('btn-load-full') || document.getElementById('btn-load-alt')) return "buttons";
			return "";
		})()`,
		&state,
		chromedp.WithPollingInterval(500*time.Millisecond),
		chromedp.WithPollingTimeout(20*time.Second),
	))

	switch state {
	case "iframe":
		// Auto-load already done.
		var src string
		_ = chromedp.Run(lessonCtx, chromedp.Evaluate(
			`(document.querySelector('.video-container iframe[src*="mediadelivery"]')||{}).src || ""`,
			&src,
		))
		return src, true, false, nil
	case "buttons":
		btnID := "btn-load-full"
		if variant == "alt" {
			btnID = "btn-load-alt"
		}
		_ = chromedp.Run(lessonCtx, chromedp.Evaluate(
			fmt.Sprintf(`(function(){var b=document.getElementById(%q); if(b){b.click(); return true;} return false;})()`, btnID),
			nil,
		))
		// Wait for the iframe to appear after the click.
		var src string
		_ = chromedp.Run(lessonCtx, chromedp.Poll(
			`(document.querySelector('.video-container iframe[src*="mediadelivery"]')||{}).src || ""`,
			&src,
			chromedp.WithPollingInterval(500*time.Millisecond),
			chromedp.WithPollingTimeout(20*time.Second),
		))
		return src, true, true, nil
	default:
		// Neither appeared within the budget — Cloudflare-side fail, log silently.
		return "", true, false, nil
	}
}

// isTimeoutError checks if an error is a context deadline/timeout.
// errors.Is traverses wrapped errors; strings.Contains catches CDP-level messages.
func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(err.Error(), "deadline exceeded") ||
		strings.Contains(err.Error(), "context deadline")
}

