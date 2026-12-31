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
	// know, so a status must not arrive before that answer is stored. The wait
	// starts when the send call is over, not when the message went out: a call
	// can send more messages after it.
	statusDelay = 3 * time.Second
)

type messageStatus struct {
	MessageID string `json:"message_id"`
	Status    string `json:"status"`
	Timestamp int64  `json:"timestamp"`
	sendReference
	// FromMe is always true: only messages from the number have a status.
	messageOrigin
}

// handleSendStarted holds the statuses of a message until its send call is over.
func (d *Dispatcher) handleSendStarted(token string, evt *whatsapp_core.SendStarted) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.held[token+"|"+evt.ID] = nil
	if evt.Reference != "" {
		d.destinations[token].references.remember(evt.ID, sendReference{Reference: evt.Reference, To: evt.To})
	}
	if to, ok := whatsapp_core.ParseAddress(evt.To); ok && to.Server == types.GroupServer {
		d.destinations[token].unconfirmedGroups.remember(evt.ID, sendReference{To: evt.To})
	}
}

// handleSent puts sent before a receipt that was quicker.
func (d *Dispatcher) handleSent(token string, book AddressBook, evt *whatsapp_core.MessageSent) {
	origin := messageOrigin{FromMe: true}
	if evt.To.Server == types.GroupServer {
		origin.GroupID = evt.To.String()
	} else {
		origin.LID = book.LID(evt.To)
	}
	sent := messageStatus{MessageID: evt.ID, Status: statusSent, Timestamp: evt.Timestamp.Unix(), messageOrigin: origin}
	key := token + "|" + evt.ID
	d.mu.Lock()
	defer d.mu.Unlock()
	if origin.GroupID != "" {
		// A receipt of a member may have reported it already. This one has
		// WhatsApp's own time, and a group message has no other status.
		d.destinations[token].unconfirmedGroups.take(evt.ID)
		d.held[key] = []messageStatus{sent}
		return
	}
	d.held[key] = append([]messageStatus{sent}, d.held[key]...)
}

// handleSendFinished lets the held statuses of a send call go. It holds the
// lock until they are queued, or a receipt that comes now could overtake them.
func (d *Dispatcher) handleSendFinished(token string, evt *whatsapp_core.SendFinished) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, id := range evt.IDs {
		key := token + "|" + id
		for _, status := range d.held[key] {
			d.enqueueStatusLocked(token, status)
		}
		delete(d.held, key)
	}
}

// handleReceipt reports that the other person got or read messages. Receipts
// also come for messages typed on the phone; the server cannot tell those
// apart after a restart, and the portal ignores ids it does not know.
//
// Receipts of groups are not reported as such: each member sends their own, and
// one of them does not mean that the group got or read the message. But the
// first one proves that the message went out, see reportGroupSent.
func (d *Dispatcher) handleReceipt(token string, book AddressBook, evt *events.Receipt) {
	// A receipt from this number is about another linked device.
	// IsGroup is also true for an own broadcast list.
	inGroup := isGroup(&evt.MessageSource)
	if evt.IsFromMe || (!inGroup && (evt.IsGroup || !isDirect(&evt.MessageSource))) {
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
	if inGroup {
		d.reportGroupSent(token, evt)
		return
	}
	origin := messageOrigin{FromMe: true, LID: book.LID(evt.Sender, evt.SenderAlt)}
	for _, id := range evt.MessageIDs {
		d.reportStatus(token, messageStatus{MessageID: id, Status: status, Timestamp: evt.Timestamp.Unix(), messageOrigin: origin})
	}
}

// reportGroupSent reports sent for messages to a group that WhatsApp did not
// confirm in time. Without it the portal would never learn that they went out.
// The time is that of the receipt.
func (d *Dispatcher) reportGroupSent(token string, evt *events.Receipt) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, id := range evt.MessageIDs {
		if sent, ok := d.destinations[token].unconfirmedGroups.take(id); ok {
			d.reportStatusLocked(token, messageStatus{
				MessageID: id, Status: statusSent, Timestamp: evt.Timestamp.Unix(),
				messageOrigin: messageOrigin{FromMe: true, GroupID: sent.To},
			})
		}
	}
}

func (d *Dispatcher) reportStatus(token string, report messageStatus) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reportStatusLocked(token, report)
}

func (d *Dispatcher) reportStatusLocked(token string, report messageStatus) {
	key := token + "|" + report.MessageID
	if waiting, held := d.held[key]; held {
		d.held[key] = append(waiting, report)
		return
	}
	d.enqueueStatusLocked(token, report)
}

func (d *Dispatcher) enqueueStatusLocked(token string, status messageStatus) {
	status.sendReference = d.destinations[token].references.of(status.MessageID)
	// One lane per message: its statuses stay in order, and the wait holds
	// up nothing else.
	d.enqueueLocked(d.statusDelay, token, callStatus, callStatus+"|"+status.MessageID, status.MessageID, status)
}
