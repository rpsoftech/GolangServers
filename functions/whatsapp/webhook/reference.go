package whatsapp_webhook

import (
	"container/list"
	"time"
)

const (
	// maxReferences is the number of messages of one token whose reference is
	// remembered, and referenceAge how long. Receipts can come days after the
	// send, when the other person opens the chat.
	maxReferences = 20000
	referenceAge  = 7 * 24 * time.Hour
)

type (
	// sendReference is what a status says about a message that was sent with a
	// reference.
	sendReference struct {
		Reference string `json:"reference,omitempty"`
		To        string `json:"to,omitempty"`
	}
	rememberedReference struct {
		sendReference
		messageID string
		until     time.Time
	}
	// references remembers the references of one token's messages. The oldest is
	// forgotten first; a status of a forgotten message goes out without a
	// reference. Guarded by Dispatcher.mu.
	references struct {
		max  int
		byID map[string]*list.Element
		age  *list.List // of rememberedReference, oldest first
	}
)

func newReferences(max int) *references {
	return &references{max: max, byID: make(map[string]*list.Element), age: list.New()}
}

func (r *references) remember(messageID string, reference sendReference) {
	if known, ok := r.byID[messageID]; ok {
		r.age.Remove(known)
	}
	r.byID[messageID] = r.age.PushBack(rememberedReference{reference, messageID, time.Now().Add(referenceAge)})
	r.forget()
}

func (r *references) of(messageID string) sendReference {
	r.forget()
	if known, ok := r.byID[messageID]; ok {
		return known.Value.(rememberedReference).sendReference
	}
	return sendReference{}
}

// take is of for a message that is then forgotten. ok is false when it is not
// known.
func (r *references) take(messageID string) (reference sendReference, ok bool) {
	r.forget()
	known, ok := r.byID[messageID]
	if !ok {
		return sendReference{}, false
	}
	r.age.Remove(known)
	delete(r.byID, messageID)
	return known.Value.(rememberedReference).sendReference, true
}

// forget drops what is too old or too much.
func (r *references) forget() {
	now := time.Now()
	for oldest := r.age.Front(); oldest != nil; oldest = r.age.Front() {
		known := oldest.Value.(rememberedReference)
		if r.age.Len() <= r.max && now.Before(known.until) {
			return
		}
		r.age.Remove(oldest)
		delete(r.byID, known.messageID)
	}
}
