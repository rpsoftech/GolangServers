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
	// addresses holds the full address per call. A call without one is not sent.
	addresses map[string]string
	// exact is true for addresses an admin typed in full. They can hold a key in
	// the path or query, so never log more than their scheme and host.
	exact bool
	// description says for the log where the calls go.
	description string
	secret      string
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
	to := target{secret: secret, groupMessages: config.GroupMessages}
	urls := []struct{ call, address string }{
		{callIncoming, strings.TrimSpace(config.URLs.Incoming)},
		{callOutgoing, strings.TrimSpace(config.URLs.Outgoing)},
		{callStatus, strings.TrimSpace(config.URLs.Status)},
	}
	hasPortal := strings.TrimSpace(config.PortalURL) != ""
	hasURLs := urls[0].address+urls[1].address+urls[2].address != ""
	if hasPortal && hasURLs {
		return target{}, errors.New("set portalUrl or urls, not both")
	}
	if !hasPortal && !hasURLs {
		return target{}, errors.New("set portalUrl, or at least one of incoming, outgoing and status in urls")
	}
	if hasURLs {
		to.exact = true
		to.addresses = make(map[string]string, len(urls))
		hosts := make([]string, len(urls))
		for i, event := range urls {
			hosts[i] = event.call + " off"
			if event.address == "" {
				continue
			}
			host, err := checkExactAddress(event.address)
			if err != nil {
				return target{}, fmt.Errorf("the %s address in urls %w", event.call, err)
			}
			to.addresses[event.call] = event.address
			hosts[i] = event.call + " " + host
		}
		to.description = "exact addresses (" + strings.Join(hosts, ", ") + ")"
		return to, nil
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
	to.description = address.Scheme + "://" + address.Host + basePath
	to.addresses = map[string]string{
		callIncoming: to.description + callIncoming,
		callOutgoing: to.description + callOutgoing,
		callStatus:   to.description + callStatus,
	}
	return to, nil
}

// checkExactAddress checks an address that is called as typed, and returns the
// part that may be logged. Errors never hold any of the address: a typing
// mistake can put a key anywhere in it.
func checkExactAddress(typed string) (host string, err error) {
	address, err := url.Parse(typed)
	switch {
	case err != nil || address.Hostname() == "":
		return "", errors.New("is not a full web address, like https://app.example.com/hooks/in")
	case strings.ContainsFunc(typed, unicode.IsSpace):
		// Go would send a space in the query as it is, which breaks the request.
		return "", errors.New("holds a space")
	case address.User != nil:
		return "", errors.New("must not hold a login")
	case strings.Contains(typed, "#"):
		return "", errors.New("must not hold a # part")
	case address.Scheme != "https" && !(address.Scheme == "http" && isLoopback(address.Hostname())):
		return "", errors.New("must start with https://")
	}
	return address.Scheme + "://" + address.Host, nil
}

// loggable returns err without the address when that may hold a key.
func (t target) loggable(err error) error {
	var withAddress *url.Error
	if !t.exact || !errors.As(err, &withAddress) {
		return err
	}
	// net/http has no error type for this. Its text holds the Location header,
	// which often repeats the path.
	if strings.Contains(withAddress.Err.Error(), "Location header") {
		return errors.New("the app answered with a redirect to a broken address")
	}
	return withAddress.Err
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
		levellog.Infof("[webhook] token %s: reporting to %s, group messages: %v", whatsapp_interfaces.MaskToken(token), parsed.description, parsed.groupMessages)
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
