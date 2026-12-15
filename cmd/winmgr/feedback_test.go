package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComposeFeedbackValidationLinksAndRedaction(t *testing.T) {
	cfg := &Config{
		Mounts: []MountConfig{
			{ID: "x", Label: "Work", DriveLetter: "X:", AccountEmail: "secret@company.com", Provider: "onedrive"},
			{ID: "m", Label: "MEGA", DriveLetter: "M:", AccountEmail: "secret.mega@example.com", Provider: "mega"},
		},
	}
	runtimes := []MountRuntime{
		{Config: cfg.Mounts[0], State: StateHealthy},
		{Config: cfg.Mounts[1], State: StateFailed},
	}

	// Reject invalid topic, severity, or blank title/description.
	_, err := ComposeFeedback(FeedbackRequest{Topic: "unknown", Severity: "high", Title: "a", Description: "b"}, "v1.0.0", cfg, runtimes)
	assert.Error(t, err)
	_, err = ComposeFeedback(FeedbackRequest{Topic: "sync_mount", Severity: "urgent", Title: "a", Description: "b"}, "v1.0.0", cfg, runtimes)
	assert.Error(t, err)
	_, err = ComposeFeedback(FeedbackRequest{Topic: "sync_mount", Severity: "high", Title: " ", Description: "b"}, "v1.0.0", cfg, runtimes)
	assert.Error(t, err)
	_, err = ComposeFeedback(FeedbackRequest{Topic: "sync_mount", Severity: "high", Title: "a", Description: " "}, "v1.0.0", cfg, runtimes)
	assert.Error(t, err)

	res, err := ComposeFeedback(FeedbackRequest{
		Topic:             "sync_mount",
		Severity:          "high",
		Title:             "Ổ M không tự mở Explorer",
		Description:       "Bấm mở ổ M: nhưng không hiện thư mục.",
		Language:          "vi",
		IncludeSystemInfo: true,
	}, "v1.0.0", cfg, runtimes)
	require.NoError(t, err)

	assert.Equal(t, "nguyenmanh.mhs@gmail.com", res.Recipient)
	assert.Equal(t, "[rClone Cloud Drive] [HIGH] [Sync & Mount] Ổ M không tự mở Explorer", res.Subject)
	assert.Contains(t, res.Body, "App Version: v1.0.0")
	assert.Contains(t, res.Body, "Mounts: 2 total (2 active, 1 error) | Providers: onedrive=1, mega=1")
	assert.NotContains(t, res.Body, "secret@company.com")
	assert.NotContains(t, res.Body, "secret.mega@example.com")

	assert.Contains(t, res.GmailURL, "https://mail.google.com/mail/?")
	assert.Contains(t, res.GmailURL, "to=nguyenmanh.mhs%40gmail.com")
	assert.Contains(t, res.MailtoURL, "mailto:nguyenmanh.mhs@gmail.com?")
	assert.NotContains(t, res.MailtoURL, "+")
	assert.Contains(t, res.GitHubIssueURL, "https://github.com/nguyenmanhmhs-sketch/rclone/issues/new?")
}

func TestIsApprovedFeedbackOpenURL(t *testing.T) {
	assert.True(t, isApprovedFeedbackOpenURL("https://mail.google.com/mail/?view=cm&fs=1&to=nguyenmanh.mhs@gmail.com"))
	assert.True(t, isApprovedFeedbackOpenURL("https://github.com/nguyenmanhmhs-sketch/rclone/issues/new?title=bug"))
	assert.False(t, isApprovedFeedbackOpenURL("https://evil.example.com/phish"))
	assert.False(t, isApprovedFeedbackOpenURL("javascript:alert(1)"))
}
