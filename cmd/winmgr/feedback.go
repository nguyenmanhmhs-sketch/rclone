package main

import (
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strings"
)

const (
	feedbackRecipientEmail   = "nguyenmanh.mhs@gmail.com"
	feedbackGitHubIssueURL   = "https://github.com/nguyenmanhmhs-sketch/rclone/issues/new"
	feedbackGmailComposeBase = "https://mail.google.com/mail/"
)

// FeedbackRequest captures structured user feedback or bug report fields.
type FeedbackRequest struct {
	Topic             string `json:"topic"`
	Severity          string `json:"severity"`
	Title             string `json:"title"`
	Description       string `json:"description"`
	Language          string `json:"language,omitempty"`
	IncludeSystemInfo bool   `json:"includeSystemInfo"`
}

// FeedbackComposed returns the formatted subject, body, and target links to submit feedback.
type FeedbackComposed struct {
	Recipient      string `json:"recipient"`
	Topic          string `json:"topic"`
	Severity       string `json:"severity"`
	Subject        string `json:"subject"`
	Body           string `json:"body"`
	GmailURL       string `json:"gmailUrl"`
	MailtoURL      string `json:"mailtoUrl"`
	GitHubIssueURL string `json:"githubIssueUrl"`
}

var feedbackTopics = map[string]string{
	"sync_mount":      "Sync & Mount",
	"account_auth":    "Account & Login",
	"ui_ux":           "UI / UX",
	"feature_request": "Feature Request",
	"other":           "Other",
}

var feedbackSeverities = map[string]string{
	"critical": "CRITICAL",
	"high":     "HIGH",
	"medium":   "MEDIUM",
	"low":      "LOW",
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "..."
}

func redactFeedbackSummary(cfg *Config, runtimes []MountRuntime) string {
	total := len(runtimes)
	if total == 0 && cfg != nil {
		total = len(cfg.Mounts)
	}
	active := 0
	errored := 0
	providers := map[string]int{}
	for _, rt := range runtimes {
		if rt.State != StateStopped {
			active++
		}
		if rt.State == StateFailed || rt.State == StateNeedsAuth || rt.State == StateDegraded {
			errored++
		}
		p := strings.ToLower(strings.TrimSpace(rt.Config.Provider))
		if p == "" {
			p = "onedrive"
		}
		providers[p]++
	}
	provParts := make([]string, 0, len(providers))
	for _, k := range []string{"onedrive", "mega"} {
		if n := providers[k]; n > 0 {
			provParts = append(provParts, fmt.Sprintf("%s=%d", k, n))
		}
	}
	for k, n := range providers {
		if k != "onedrive" && k != "mega" && n > 0 {
			provParts = append(provParts, fmt.Sprintf("%s=%d", k, n))
		}
	}
	provSummary := "none"
	if len(provParts) > 0 {
		provSummary = strings.Join(provParts, ", ")
	}
	return fmt.Sprintf("Mounts: %d total (%d active, %d error) | Providers: %s", total, active, errored, provSummary)
}

// ComposeFeedback validates a feedback request and generates formatted email/GitHub submission URLs without secrets.
func ComposeFeedback(req FeedbackRequest, appVersion string, cfg *Config, runtimes []MountRuntime) (*FeedbackComposed, error) {
	topicKey := strings.ToLower(strings.TrimSpace(req.Topic))
	topicLabel, ok := feedbackTopics[topicKey]
	if !ok {
		return nil, errors.New("chủ đề góp ý không hợp lệ")
	}

	sevKey := strings.ToLower(strings.TrimSpace(req.Severity))
	sevLabel, ok := feedbackSeverities[sevKey]
	if !ok {
		return nil, errors.New("mức độ nghiêm trọng không hợp lệ")
	}

	title := truncateRunes(strings.TrimSpace(req.Title), 160)
	if title == "" {
		return nil, errors.New("vui lòng nhập tiêu đề tóm tắt")
	}

	desc := truncateRunes(strings.TrimSpace(req.Description), 4000)
	if desc == "" {
		return nil, errors.New("vui lòng nhập nội dung chi tiết")
	}

	subject := fmt.Sprintf("[rClone Cloud Drive] [%s] [%s] %s", sevLabel, topicLabel, title)

	var body strings.Builder
	body.WriteString(fmt.Sprintf("Topic: %s (%s)\n", topicLabel, topicKey))
	body.WriteString(fmt.Sprintf("Severity: %s\n", sevLabel))
	body.WriteString(fmt.Sprintf("Summary: %s\n\n", title))
	body.WriteString("Description:\n")
	body.WriteString(desc)
	body.WriteString("\n")

	if req.IncludeSystemInfo {
		ver := strings.TrimSpace(appVersion)
		if ver == "" {
			ver = "dev"
		}
		lang := strings.TrimSpace(req.Language)
		if lang == "" {
			lang = "vi"
		}
		body.WriteString("\n--- System Info (Redacted) ---\n")
		body.WriteString(fmt.Sprintf("App Version: %s\n", ver))
		body.WriteString(fmt.Sprintf("Platform: %s/%s\n", runtime.GOOS, runtime.GOARCH))
		body.WriteString(fmt.Sprintf("Language: %s\n", lang))
		body.WriteString(redactFeedbackSummary(cfg, runtimes))
		body.WriteString("\n")
	}

	bodyText := body.String()
	// Cap query-encoded URL body safely so browsers and Gmail do not truncate or reject overly long URLs.
	urlBody := truncateRunes(bodyText, 1800)

	gmailQ := url.Values{}
	gmailQ.Set("view", "cm")
	gmailQ.Set("fs", "1")
	gmailQ.Set("to", feedbackRecipientEmail)
	gmailQ.Set("su", subject)
	gmailQ.Set("body", urlBody)

	mailtoQ := url.Values{}
	mailtoQ.Set("subject", subject)
	mailtoQ.Set("body", urlBody)

	ghQ := url.Values{}
	ghQ.Set("title", fmt.Sprintf("[%s] [%s] %s", sevLabel, topicLabel, title))
	ghQ.Set("body", urlBody)

	return &FeedbackComposed{
		Recipient:      feedbackRecipientEmail,
		Topic:          topicKey,
		Severity:       sevKey,
		Subject:        subject,
		Body:           bodyText,
		GmailURL:       feedbackGmailComposeBase + "?" + gmailQ.Encode(),
		MailtoURL:      "mailto:" + feedbackRecipientEmail + "?" + strings.ReplaceAll(mailtoQ.Encode(), "+", "%20"),
		GitHubIssueURL: feedbackGitHubIssueURL + "?" + ghQ.Encode(),
	}, nil
}

// isApprovedFeedbackOpenURL restricts server-side browser launches to known Gmail compose or GitHub issue URLs.
func isApprovedFeedbackOpenURL(rawURL string) bool {
	return strings.HasPrefix(rawURL, feedbackGmailComposeBase+"?") ||
		strings.HasPrefix(rawURL, feedbackGitHubIssueURL+"?")
}
