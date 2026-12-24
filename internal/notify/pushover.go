package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// pushover sends to one user or delivery group with the operator's own app.
type pushover struct {
	cfg Config
	env *Env
	api string
}

// Put the most useful detail first so a short lock-screen preview stands alone.
func pushoverText(m Message) (string, string) {
	if m.Event == Test {
		m.URL = ""
		return m.Subject(), m.Text()
	}
	if m.Event == Resolved {
		title := "🟢 Resolved: " + m.Title
		if m.offlineName != "" {
			title = "🟢 Offline alert cleared for " + m.offlineName
			if m.online {
				title = "🟢 " + m.offlineName + " is back online"
			}
		}
		body := "Alert resolved."
		if !m.OpenedAt.IsZero() && m.ResolvedAt.After(m.OpenedAt) {
			body = "Alert resolved after " + pushAge(m.ResolvedAt.Sub(m.OpenedAt)) + "."
		}
		return title, body
	}
	icon := "🔵 "
	switch m.Severity {
	case "warning":
		icon = "🟠 "
	case "critical":
		icon = "🔴 "
	}
	title := m.Title
	detail := strings.TrimSpace(m.Detail)
	if m.offlineName != "" && !m.lastSeen.IsZero() && !m.At.Before(m.lastSeen) {
		detail = "Last seen " + pushAge(m.At.Sub(m.lastSeen)) + " ago."
	}
	switch m.Event {
	case Reminder:
		title = "Still open: " + title
	case Escalated:
		title = "Escalated: " + title
	case Opened, Resolved, Test:
		// Only reminders and escalations need a prefix.
	}
	if detail == "" {
		detail = m.Facts()
	}
	return icon + title, detail
}

func pushAge(d time.Duration) string {
	minutes := int(d.Round(time.Minute) / time.Minute)
	if minutes == 1 {
		return "1 minute"
	}
	if minutes > 1 && minutes < 60 {
		return fmt.Sprintf("%d minutes", minutes)
	}
	return Age(d)
}

func (p pushover) Send(ctx context.Context, m Message) error {
	// Keep the link separate so truncating a long message can't break it.
	link := m.URL
	title, body := pushoverText(m)
	title = trunc(oneLine(title), 250)
	form := url.Values{
		"token": {p.cfg.Token}, "user": {p.cfg.UserKey},
		"title": {title}, "message": {trunc(body, 1024)},
	}
	if link != "" && utf8.RuneCountInString(link) <= 512 {
		form.Set("url", link)
		label := "View alert"
		if m.Event == Test {
			label = "Notification settings"
		}
		form.Set("url_title", label)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.api, strings.NewReader(form.Encode()))
	if err != nil {
		return scrub(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Bield")
	res, err := p.env.Client.Do(req)
	if err != nil {
		return scrub(err)
	}
	defer func() { _ = res.Body.Close() }()
	// Never include the response body in errors. It can echo submitted keys.
	if res.StatusCode >= 400 && res.StatusCode < 500 {
		return fmt.Errorf("%w: %w", errRejected, &StatusError{Code: res.StatusCode})
	}
	if res.StatusCode != http.StatusOK {
		return &StatusError{Code: res.StatusCode}
	}
	var result struct {
		Status int `json:"status"`
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, &result) != nil {
		return errors.New("invalid response from Pushover")
	}
	if result.Status != 1 {
		return errRejected
	}
	return nil
}
