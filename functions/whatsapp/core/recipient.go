package whatsapp_core

import (
	"context"
	"errors"
	"regexp"
	"strings"

	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	"go.mau.fi/whatsmeow/types"
)

var (
	lidPattern = regexp.MustCompile(`^[0-9]{7,}@lid$`)
	// An old group id is the number of its maker, a hyphen and a time.
	groupPattern = regexp.MustCompile(`^[0-9]{7,}(-[0-9]+)?@g\.us$`)

	errGroupsOff = errors.New("group messages are off for this number")
)

// ParseAddress reads a recipient that is a hidden user id (123...@lid) or a
// group (123...@g.us). ok is false for anything else, also for a phone number.
func ParseAddress(recipient string) (address types.JID, ok bool) {
	user, _, _ := strings.Cut(recipient, "@")
	switch {
	case lidPattern.MatchString(recipient):
		return types.NewJID(user, types.HiddenUserServer), true
	case groupPattern.MatchString(recipient):
		return types.NewJID(user, types.GroupServer), true
	}
	return types.JID{}, false
}

// IsOnWhatsApp comes before the messages to a recipient. The address it answers
// can differ from the number of the caller, so that is kept here. A LID or a
// group is an address already and is not looked up. Every send passes here, so
// this is where a group is refused for a number without groupMessages.
func (c *reportingClient) IsOnWhatsApp(ctx context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
	if len(phones) != 1 {
		return c.mediaClient.IsOnWhatsApp(ctx, phones)
	}
	c.recipient = strings.TrimPrefix(phones[0], "+")
	address, ok := ParseAddress(c.recipient)
	if !ok {
		return c.mediaClient.IsOnWhatsApp(ctx, phones)
	}
	if address.Server == types.GroupServer && !whatsapp_config.WhatsappNumberConfigMap.GroupMessagesOn(c.connection.Token) {
		return nil, errGroupsOff
	}
	return []types.IsOnWhatsAppResponse{{Query: c.recipient, JID: address, IsIn: true}}, nil
}
