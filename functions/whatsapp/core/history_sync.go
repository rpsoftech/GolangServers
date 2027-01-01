package whatsapp_core

import (
	"log/slog"
	"sync"

	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
)

// setHistorySync makes client skip the old messages of the phone when the
// config turns history sync off for this number. Call it before connecting.
func (connection *WhatsappConnection) setHistorySync(client *whatsmeow.Client) {
	if whatsapp_config.WhatsappNumberConfigMap.HistorySyncOn(connection.Token) {
		return
	}
	// whatsmeow still confirms each part to the phone, but leaves the download
	// to us.
	client.ManualHistorySyncDownload = true
	var oneAtATime sync.Mutex
	client.AddEventHandler(func(evt any) {
		message, ok := evt.(*events.Message)
		// Only the own phone may send history.
		if !ok || !message.Info.IsFromMe {
			return
		}
		part := message.Message.GetProtocolMessage().GetHistorySyncNotification()
		if part == nil || isMessageHistory(part.GetSyncType()) {
			return
		}
		go func() {
			oneAtATime.Lock()
			defer oneAtATime.Unlock()
			readHistoryPart(client, part)
		}()
	})
}

// isMessageHistory reports the parts with old messages. The other parts are
// small and hold the privacy tokens, the phone number to LID list and settings,
// which WhatsApp may ask for in a send.
func isMessageHistory(part waE2E.HistorySyncType) bool {
	return part == waE2E.HistorySyncType_RECENT || part == waE2E.HistorySyncType_FULL
}

// readHistoryPart does what whatsmeow does with each part when it downloads
// them itself.
func readHistoryPart(client *whatsmeow.Client, part *waE2E.HistorySyncNotification) {
	ctx := client.BackgroundEventCtx
	if _, err := client.DownloadHistorySync(ctx, part, true); err != nil {
		slog.Error("[whatsapp] history sync part failed", "type", part.GetSyncType().String(), "error", err)
		return
	}
	if part.GetDirectPath() == "" {
		return // it came inside the message
	}
	if err := client.DeleteMedia(ctx, whatsmeow.MediaHistory, part.GetDirectPath(), part.GetFileEncSHA256(), part.GetEncHandle()); err != nil {
		slog.Warn("[whatsapp] history sync part not deleted from WhatsApp", "error", err)
	}
}
