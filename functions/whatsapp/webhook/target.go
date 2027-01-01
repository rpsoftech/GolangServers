// Package whatsapp_webhook reports WhatsApp messages and their status to a
// portal over HTTP.
package whatsapp_webhook

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"unicode"

	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	"github.com/rpsoftech/golang-servers/utility/ops/levellog"
)

// basePath is where the portal takes the webhook calls.
const basePath = "/api/v1/public/whatsapp/"

// target is a checked webhook setting.
type target struct {
	baseURL string // portal address and basePath, with a trailing slash
	secret  string
	// groupMessages also reports messages in groups. Sends to groups ask the
	// config itself, so they also work without a portal.
	groupMessages bool
}

// parseTarget checks one webhook setting. The secret travels in a header, so
// plain http is allowed only to this machine. Errors never hold the secret.
func parseTarget(config whatsapp_interfaces.WebhookConfig) (target, error) {
	secret := strings.TrimSpace(config.Secret)
	if secret == "" {
		return target{}, errors.New("secret is empty")
	}
	// Go refuses to send a header with a control character, so every call
	// would fail.
	if strings.ContainsFunc(secret, unicode.IsControl) {
		return target{}, errors.New("secret holds a line break or another control character")
	}
	address, err := url.Parse(strings.TrimSpace(config.PortalURL))
	if err != nil {
		return target{}, errors.New("portalUrl is not a web address")
	}
	if address.Host == "" || address.User != nil || address.RawQuery != "" || address.Fragment != "" || strings.Trim(address.Path, "/") != "" {
		return target{}, errors.New("portalUrl must be only an address, like https://portal.example.com")
	}
	if address.Scheme != "https" && !(address.Scheme == "http" && isLoopback(address.Hostname())) {
		return target{}, fmt.Errorf("portalUrl must start with https://, not %q", address.Scheme)
	}
	return target{baseURL: address.Scheme + "://" + address.Host + basePath, secret: secret, groupMessages: config.GroupMessages}, nil
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// loadTargets checks every setting. A bad one is logged and left out, so a
// typing mistake for one number does not stop the server for the others.
func loadTargets(configs map[string]whatsapp_interfaces.WebhookConfig) map[string]target {
	targets := make(map[string]target, len(configs))
	for token, config := range configs {
		parsed, err := parseTarget(config)
		if err != nil {
			levellog.Errorf("[webhook] token %s: webhook is off: %v", whatsapp_interfaces.MaskToken(token), err)
			continue
		}
		levellog.Infof("[webhook] token %s: reporting to %s, group messages: %v", whatsapp_interfaces.MaskToken(token), parsed.baseURL, parsed.groupMessages)
		targets[token] = parsed
	}
	return targets
}

// ForKnownTokens returns the settings whose token is in tokens. Any other
// token is most likely a typing mistake: it is logged and left out, because
// no number would ever report through it.
func ForKnownTokens(configs map[string]whatsapp_interfaces.WebhookConfig, tokens map[string]string) map[string]whatsapp_interfaces.WebhookConfig {
	known := make(map[string]whatsapp_interfaces.WebhookConfig, len(configs))
	for token, config := range configs {
		if _, ok := tokens[token]; !ok {
			levellog.Errorf("[webhook] token %s: webhook is off: this token is not in tokens", whatsapp_interfaces.MaskToken(token))
			continue
		}
		known[token] = config
	}
	return known
}
