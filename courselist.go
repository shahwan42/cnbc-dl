// courselist.go — Scrape https://cloudnativebasecamp.com/courseslist/ for the
// list of courses + per-course accessibility flag.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

type Course struct {
	Title        string
	URL          string
	Slug         string
	Downloadable bool
}

const courseListURL = "https://cloudnativebasecamp.com/courseslist/"

// scrapeCourseList opens the courses list page, verifies login, and returns
// every course card with a downloadable flag derived from the access badge.
func scrapeCourseList(allocCtx context.Context) ([]Course, error) {
	logf("Connecting to Brave and scraping course list...")

	tabCtx, tabCancel := chromedp.NewContext(allocCtx, chromedpLogOpt())
	defer tabCancel()

	loadCtx, loadCancel := context.WithTimeout(tabCtx, 30*time.Second)
	defer loadCancel()

	var bodyClass string
	if err := chromedp.Run(loadCtx,
		chromedp.Navigate(courseListURL),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`document.body.className`, &bodyClass),
	); err != nil {
		return nil, fmt.Errorf("loading %s: %w", courseListURL, err)
	}

	if !strings.Contains(bodyClass, "logged-in") {
		notLoggedInExit(courseListURL)
	}
	logf("  ✓ Logged in")

	// Each course card lives in `.course-access-wrap` with an anchor to
	// /courses/<slug>/ and a `.course-access-label` whose text is
	// "You have access" when the logged-in user can open the course.
	// Missing label or any other text = locked.
	var raw string
	if err := chromedp.Run(loadCtx, chromedp.Evaluate(`
		(function(){
			var wraps = Array.from(document.querySelectorAll('.course-access-wrap'));
			return JSON.stringify(wraps.map(function(w){
				var a = w.querySelector('a[href*="/courses/"]');
				var label = w.querySelector('.course-access-label');
				var img = w.querySelector('img');
				return {
					href: a ? a.href : '',
					labelText: label ? label.textContent.trim() : '',
					imgAlt: img ? (img.getAttribute('alt') || '') : ''
				};
			}));
		})()
	`, &raw)); err != nil {
		return nil, fmt.Errorf("scraping course wraps: %w", err)
	}

	type rawCard struct {
		Href      string `json:"href"`
		LabelText string `json:"labelText"`
		ImgAlt    string `json:"imgAlt"`
	}
	var cards []rawCard
	if err := json.Unmarshal([]byte(raw), &cards); err != nil {
		return nil, fmt.Errorf("parsing scrape JSON: %w", err)
	}

	courses := make([]Course, 0, len(cards))
	seen := map[string]bool{}
	for _, c := range cards {
		if c.Href == "" {
			continue
		}
		slug := path.Base(path.Clean(c.Href))
		if slug == "" || slug == "." || slug == "/" {
			continue
		}
		if seen[slug] {
			continue
		}
		seen[slug] = true

		title := strings.TrimSpace(c.ImgAlt)
		if title == "" {
			title = humanTitle(slug)
		}
		courses = append(courses, Course{
			Title:        title,
			URL:          c.Href,
			Slug:         slug,
			Downloadable: strings.EqualFold(strings.TrimSpace(c.LabelText), "You have access"),
		})
	}

	return courses, nil
}

// humanTitle turns a slug like "node-js-from-scratch" into "Node Js From Scratch".
func humanTitle(slug string) string {
	parts := strings.Split(slug, "-")
	for i, p := range parts {
		if p == "" {
			continue
		}
		parts[i] = strings.ToUpper(p[:1]) + p[1:]
	}
	return strings.Join(parts, " ")
}
