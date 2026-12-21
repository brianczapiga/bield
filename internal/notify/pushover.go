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
	"unicode/utf8"
)

// pushover sends to one user or delivery group with the operator's own app.
type pushover struct {
	cfg Config
	env *Env
	api string
}

func (p pushover) Send(ctx context.Context, m Message) error {
	// Keep the link separate so truncating a long message can't break it.
	link := m.URL
	m.URL = ""
	title := trunc(oneLine(m.Subject()), 250)
	body := strings.TrimSpace(m.Text())
	if body == "" {
		body = title
	}
	form := url.Values{
		"token": {p.cfg.Token}, "user": {p.cfg.UserKey},
		"title": {title}, "message": {trunc(body, 1024)},
	}
	if link != "" && utf8.RuneCountInString(link) <= 512 {
		form.Set("url", link)
		form.Set("url_title", trunc("Open in "+oneLine(m.Instance), 100))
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
