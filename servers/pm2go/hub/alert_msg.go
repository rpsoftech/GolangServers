package hub

import (
	"errors"
	"fmt"
	"html"
	"net/url"
	"strings"
	"unicode"
)

// Runbook links and descriptions in notifications (issue #136).

const (
	maxRunbookLen     = 2000
	maxDescriptionLen = 500
)

// validRunbook accepts an absolute http or https URL with a host, no
// credentials and no whitespace or control characters. Anything else
// (javascript:, data:, file:, relative links) is rejected, so a rule can
// never put an active link into a notification.
func validRunbook(raw string) error {
	if raw == "" {
		return nil
	}
	if len(raw) > maxRunbookLen {
		return fmt.Errorf("runbook_url is longer than %d characters", maxRunbookLen)
	}
	for _, c := range raw {
		if unicode.IsSpace(c) || unicode.IsControl(c) || strings.ContainsRune("<>\"'`", c) {
			return errors.New("runbook_url must not contain spaces, control characters or any of < > \" ' ` (percent-encode them)")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("runbook_url is not a valid URL")
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return errors.New("runbook_url must start with https:// or http://")
	}
	if u.Host == "" || u.Hostname() == "" {
		return errors.New("runbook_url needs a host")
	}
	if u.User != nil {
		return errors.New("runbook_url must not contain credentials")
	}
	return nil
}

// safeRunbook returns raw when it is a valid runbook link and "" otherwise.
// Every formatter calls it again, so a stored value that predates the
// validation can never reach a message.
func safeRunbook(raw string) string {
	if validRunbook(raw) != nil {
		return ""
	}
	return raw
}

// telegramExtras is the description and runbook link as Telegram HTML lines.
func telegramExtras(m Message) string {
	var b strings.Builder
	if m.Description != "" {
		b.WriteString("\n" + html.EscapeString(m.Description))
	}
	if u := safeRunbook(m.Runbook); u != "" {
		b.WriteString("\n<a href=\"" + html.EscapeString(u) + "\">Runbook</a>")
	}
	return b.String()
}

// slackExtras is the same for Slack mrkdwn. The link is <url|text>; "|", "<",
// ">" and "&" in the URL are percent-encoded so they cannot end the link early.
func slackExtras(m Message) string {
	var b strings.Builder
	if m.Description != "" {
		b.WriteString("\n" + slackEsc.Replace(m.Description))
	}
	if u := safeRunbook(m.Runbook); u != "" {
		u = strings.NewReplacer("|", "%7C", "<", "%3C", ">", "%3E", "&", "%26").Replace(u)
		b.WriteString("\n<" + u + "|Runbook>")
	}
	return b.String()
}

// plainExtras is the same for plain text (email, CR LF line ends).
func plainExtras(m Message) string {
	var b strings.Builder
	if m.Description != "" {
		b.WriteString("\r\n" + oneLine(m.Description))
	}
	if u := safeRunbook(m.Runbook); u != "" {
		b.WriteString("\r\nRunbook: " + u)
	}
	return b.String()
}

// htmlExtras is the same for the HTML part of an email.
func htmlExtras(m Message) string {
	var b strings.Builder
	if m.Description != "" {
		b.WriteString("<p>" + html.EscapeString(m.Description) + "</p>")
	}
	if u := safeRunbook(m.Runbook); u != "" {
		b.WriteString("<p><a href=\"" + html.EscapeString(u) + "\">Runbook</a></p>")
	}
	return b.String()
}
