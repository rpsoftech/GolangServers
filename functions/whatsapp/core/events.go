package whatsapp_core

import (
	"context"

	"go.mau.fi/whatsmeow/types"
)

// EventTap, when set, gets every whatsmeow event of every connection before
// the connection handles it. Set it once at startup, before anything
// connects. It runs on the goroutine that reads from WhatsApp, so it must
// return quickly.
var EventTap func(connection *WhatsappConnection, evt any)

// phoneLookup finds the phone number behind a hidden user id (LID).
type phoneLookup interface {
	GetPNForLID(ctx context.Context, lid types.JID) (types.JID, error)
}

// PhoneNumber returns the phone number, digits with the country code, of the
// first address that has one. WhatsApp addresses many users by a hidden id
// (LID); those are looked up in the device store. It returns "" when no
// address leads to a number.
func (connection *WhatsappConnection) PhoneNumber(addresses ...types.JID) string {
	var lookup phoneLookup
	if client := connection.getClient(); client != nil && client.Store != nil {
		lookup = client.Store.LIDs
	}
	return phoneNumber(lookup, addresses)
}

func phoneNumber(lookup phoneLookup, addresses []types.JID) string {
	for _, address := range addresses {
		switch address.Server {
		case types.DefaultUserServer, types.HostedServer, types.LegacyUserServer:
			return address.User
		}
	}
	if lookup == nil {
		return ""
	}
	for _, address := range addresses {
		if address.Server != types.HiddenUserServer && address.Server != types.HostedLIDServer {
			continue
		}
		found, err := lookup.GetPNForLID(context.Background(), types.NewJID(address.User, types.HiddenUserServer))
		if err == nil && found.User != "" {
			return found.User
		}
	}
	return ""
}
