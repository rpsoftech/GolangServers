package whatsapp_webhook

import (
	"time"

	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const (
	callStatus = "status"

	statusSent      = "sent"
	statusDelivered = "delivered"
	statusRead      = "read"

	// statusDelay holds a status back. The portal learns a message's id from
	// the answer to its send call and ignores a status for an id it does not
	// know, so a status must not arrive before that answer is stored.
	statusDelay = 3 * time.Second
)

type messageStatus struct {
	MessageID string `json:"message_id"`
	Status    string `json:"status"`
	Timestamp int64  `json:"timestamp"`
}

func (d *Dispatcher) handleSent(token string, evt *whatsapp_core.MessageSent) {
	d.reportStatus(token, evt.ID, statusSent, evt.Timestamp)
}

// handleReceipt reports that the other person got or read messages. Receipts
// also come for messages typed on the phone; the server cannot tell those
// apart after a restart, and the portal ignores ids it does not know.
func (d *Dispatcher) handleReceipt(token string, evt *events.Receipt) {
	// A receipt from this number is about another linked device.
	if evt.IsFromMe || evt.IsGroup || !isDirect(&evt.MessageSource) {
		return
	}
	var status string
	switch evt.Type {
	case types.ReceiptTypeDelivered:
		status = statusDelivered
	case types.ReceiptTypeRead, types.ReceiptTypePlayed:
		status = statusRead
	default:
		return
	}
	for _, id := range evt.MessageIDs {
		d.reportStatus(token, id, status, evt.Timestamp)
	}
}

func (d *Dispatcher) reportStatus(token, messageID, status string, at time.Time) {
	// One lane per message: its statuses stay in order, and the wait holds
	// up nothing else.
	d.enqueueAfter(d.statusDelay, token, callStatus, callStatus+"|"+messageID, messageID, messageStatus{
		MessageID: messageID, Status: status, Timestamp: at.Unix(),
	})
}
