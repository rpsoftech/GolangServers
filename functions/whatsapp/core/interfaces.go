package whatsapp_core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/mdp/qrterminal/v3"
	"github.com/rpsoftech/golang-servers/env"
	whatsapp_functions "github.com/rpsoftech/golang-servers/functions/whatsapp"
	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	"github.com/rpsoftech/golang-servers/interfaces"
	utility_functions "github.com/rpsoftech/golang-servers/utility/functions"
	"github.com/rpsoftech/golang-servers/utility/ops/levellog"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

type (
	ParentData struct {
		DeviceStore  *store.Device
		SqlContainer *sqlstore.Container
	}
	// WhatsappConnection is read by HTTP handlers and written by whatsmeow
	// event goroutines. Mutable fields are guarded by mu; use the accessors.
	WhatsappConnection struct {
		*ParentData
		Token string

		mu               sync.RWMutex
		client           *whatsmeow.Client
		number           string
		connectionStatus int
		qrCodeString     string
		syncFinished     bool
		// stopReason says why WhatsApp ended the connection (statusStopped).
		stopReason string
		// wasConnected is set by the first login. See StatusV1.
		wasConnected bool
	}

	// IWhatsappConnectionMap is a token -> connection registry safe for
	// concurrent use.
	IWhatsappConnectionMap struct {
		mu          sync.RWMutex
		connections map[string]*WhatsappConnection
	}
)

var (
	OutPutFilePath = ""
	ConnectionMap  = &IWhatsappConnectionMap{connections: make(map[string]*WhatsappConnection)}
)

func (cm *IWhatsappConnectionMap) Get(token string) (*WhatsappConnection, bool) {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	connection, ok := cm.connections[token]
	return connection, ok
}

func (cm *IWhatsappConnectionMap) Set(token string, connection *WhatsappConnection) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.connections[token] = connection
}

func (cm *IWhatsappConnectionMap) Delete(token string) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	delete(cm.connections, token)
}

func (connection *WhatsappConnection) getClient() *whatsmeow.Client {
	connection.mu.RLock()
	defer connection.mu.RUnlock()
	return connection.client
}

const (
	statusWaiting      = 0  // waits for a QR scan or the first connect
	statusConnected    = 1  // can send
	statusReconnecting = 2  // connection lost, whatsmeow connects again by itself
	statusLoggedOut    = -1 // needs a new QR scan
	statusStopped      = -2 // ended by WhatsApp, needs a new start call
)

// Status returns 0 (waiting for QR scan), 1 (connected), 2 (connection lost,
// reconnecting), -1 (logged out) or -2 (stopped by WhatsApp).
func (connection *WhatsappConnection) Status() int {
	connection.mu.RLock()
	defer connection.mu.RUnlock()
	return connection.connectionStatus
}

func (connection *WhatsappConnection) setStatus(status int) {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	connection.connectionStatus = status
}

// IsLoggedIn reports whether the number needs no QR scan: it is connected, or it
// is offline because the connection was lost or ended by WhatsApp. That includes
// a paired number that was never online.
func (connection *WhatsappConnection) IsLoggedIn() bool {
	switch connection.Status() {
	case statusConnected, statusReconnecting, statusStopped:
		return true
	}
	return false
}

// StatusV1 is Status as version 1 callers know it: a number that was connected
// stays 1 until it logs out, also while it is offline. Their answers must not
// change.
func (connection *WhatsappConnection) StatusV1() int {
	connection.mu.RLock()
	defer connection.mu.RUnlock()
	switch connection.connectionStatus {
	case statusReconnecting, statusStopped:
		if connection.wasConnected {
			return statusConnected
		}
		return statusWaiting
	}
	return connection.connectionStatus
}

// markReconnecting notes a lost connection. A number that waits for a QR scan,
// is logged out or was stopped keeps its status: nothing connects it again.
func (connection *WhatsappConnection) markReconnecting() {
	client := connection.getClient()
	paired := client != nil && client.Store.ID != nil
	connection.mu.Lock()
	defer connection.mu.Unlock()
	if connection.connectionStatus == statusConnected || (connection.connectionStatus == statusWaiting && paired) {
		connection.connectionStatus = statusReconnecting
	}
}

// markStopped notes that WhatsApp ended the connection and that whatsmeow will
// not connect again.
func (connection *WhatsappConnection) markStopped(reason string) {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	if connection.connectionStatus == statusLoggedOut {
		return
	}
	connection.connectionStatus = statusStopped
	connection.stopReason = reason
}

// QRCode returns the latest QR code string, empty if none was issued.
func (connection *WhatsappConnection) QRCode() string {
	connection.mu.RLock()
	defer connection.mu.RUnlock()
	return connection.qrCodeString
}

func (connection *WhatsappConnection) Number() string {
	connection.mu.RLock()
	defer connection.mu.RUnlock()
	return connection.number
}

func (connection *WhatsappConnection) SyncFinished() bool {
	connection.mu.RLock()
	defer connection.mu.RUnlock()
	return connection.syncFinished
}

func (connection *WhatsappConnection) setSyncFinished(finished bool) {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	connection.syncFinished = finished
}

// ReturnStatusError returns why the connection cannot send, or nil.
func (connection *WhatsappConnection) ReturnStatusError() error {
	return connection.statusError(connection.Status())
}

// ReturnStatusErrorV1 is ReturnStatusError for version 1 callers. A number that
// is offline gives no error: its sends answer false per number.
func (connection *WhatsappConnection) ReturnStatusErrorV1() error {
	return connection.statusError(connection.StatusV1())
}

func (connection *WhatsappConnection) statusError(status int) error {
	switch status {
	case statusWaiting:
		return &interfaces.RequestError{
			StatusCode: http.StatusNotFound,
			Code:       interfaces.ERROR_CONNECTION_NOT_INITIALIZED,
			Message:    "Connection Not Initialized QR SCANNED",
			Name:       "ERROR_CONNECTION_NOT_INITIALIZED",
			Extra:      []string{connection.QRCode()},
		}
	case statusLoggedOut:
		return &interfaces.RequestError{
			StatusCode: http.StatusNotFound,
			Code:       interfaces.ERROR_CONNECTION_LOGGED_OUT,
			Message:    "Connection Logged Out",
			Name:       "ERROR_CONNECTION_LOGGED_OUT",
		}
	case statusReconnecting:
		return &interfaces.RequestError{
			StatusCode: http.StatusServiceUnavailable,
			Code:       interfaces.ERROR_CONNECTION_RECONNECTING,
			Message:    "Connection to WhatsApp lost, reconnecting. Try again in a moment",
			Name:       "ERROR_CONNECTION_RECONNECTING",
		}
	case statusStopped:
		connection.mu.RLock()
		stopReason := connection.stopReason
		connection.mu.RUnlock()
		return &interfaces.RequestError{
			StatusCode: http.StatusConflict,
			Code:       interfaces.ERROR_CONNECTION_STOPPED,
			Message:    fmt.Sprintf("WhatsApp ended the connection: %s. Call start to connect again", stopReason),
			Name:       "ERROR_CONNECTION_STOPPED",
		}
	}
	return nil
}

// connectClient opens the connection to WhatsApp. Tests replace it.
var connectClient = (*whatsmeow.Client).Connect

// ConnectAndGetQRCode connects the number. For a new device it returns when
// the pairing is over: done, expired or failed to connect. A paired device gets
// no error while whatsmeow keeps trying to connect in the background.
func (connection *WhatsappConnection) ConnectAndGetQRCode() error {
	ConnectionMap.Set(connection.Token, connection)
	client := connection.getClient()
	if client.Store.ID == nil {
		if whatsapp_config.Env.OPEN_BROWSER_FOR_SCAN {
			go func(token string) {
				levellog.Debugf("Opening Browser for Token %s", maskToken(token))
				utility_functions.OpenBrowser(fmt.Sprintf("http://127.0.0.1:%s/scan/%s", env.GetServerPort(env.PORT_KEY), token))
			}(connection.Token)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		qrChan, err := client.GetQRChannel(ctx)
		if err != nil {
			levellog.Errorf("[whatsapp] QR codes for %s: %v", maskToken(connection.Token), err)
			return err
		}
		// Without a connection nothing ever closes qrChan.
		if err := connectClient(client); err != nil {
			levellog.Errorf("[whatsapp] connect for %s: %v", maskToken(connection.Token), err)
			return err
		}
		for evt := range qrChan {
			if evt.Event == "code" {
				connection.mu.Lock()
				connection.qrCodeString = evt.Code
				connection.mu.Unlock()
				if !whatsapp_config.Env.OPEN_BROWSER_FOR_SCAN {
					levellog.Infof("[whatsapp] scan this QR code for %s", maskToken(connection.Token))
					qrterminal.GenerateHalfBlock(evt.Code, qrterminal.L, os.Stdout)
				}
			} else if evt != whatsmeow.QRChannelSuccess {
				reason := evt.Event
				if evt.Error != nil {
					reason += ": " + evt.Error.Error()
				}
				levellog.Warnf("[whatsapp] registration of %s not completed: %s", maskToken(connection.Token), reason)
			}
		}
	} else {
		if err := connectClient(client); err != nil {
			levellog.Errorf("[whatsapp] connect for %s: %v", maskToken(connection.Token), err)
			return err
		}
	}
	return nil
}

// closeTheConnection cleans up after a logout and shows a new QR code. The
// connection stays in ConnectionMap meanwhile, so a start call cannot open a
// second client. If nobody scans the code, the token is released.
func (connection *WhatsappConnection) closeTheConnection() {
	ctx := context.Background()
	connection.setStatus(-1)
	oldClient := connection.getClient()
	if err := oldClient.Logout(ctx); err != nil {
		oldClient.Disconnect()
		oldClient.Store.Delete(ctx)
	}
	levellog.Warnf("[whatsapp] %s logged out, a new QR scan is needed", connection.Number())
	whatsapp_config.WhatsappNumberConfigMap.DeleteJID(connection.Token)
	whatsapp_config.WhatsappNumberConfigMap.Save()

	connection.mu.Lock()
	connection.qrCodeString = ""
	oldDeviceStore := connection.ParentData.DeviceStore
	connection.mu.Unlock()

	connection.ParentData.SqlContainer.DeleteDevice(ctx, oldDeviceStore)
	deviceStore := connection.ParentData.SqlContainer.NewDevice()
	client := whatsmeow.NewClient(deviceStore, clientLog{"Client", slog.LevelError})
	client.EnableAutoReconnect = true
	// The new client needs the handler too, otherwise Connected never fires
	// after the user scans the new QR and the connection stays logged out.
	client.AddEventHandler(connection.eventHandler)
	connection.setHistorySync(client)

	connection.mu.Lock()
	connection.client = client
	connection.ParentData.DeviceStore = deviceStore
	connection.mu.Unlock()

	go connection.connectOrRelease()
}

func (connection *WhatsappConnection) eventHandler(evt interface{}) {
	if EventTap != nil {
		EventTap(connection, evt)
	}
	ctx := context.Background()
	switch v := evt.(type) {
	case *events.LoggedOut:
		connection.closeTheConnection()
	case *events.PairSuccess:
		levellog.Infof("[whatsapp] %s registration completed", v.ID.User)
	case *events.Connected:
		client := connection.getClient()
		client.Store.Save(ctx)
		number := client.Store.ID.User
		jid := client.Store.ID.String()
		connection.mu.Lock()
		connection.number = number
		connection.connectionStatus = statusConnected
		connection.stopReason = ""
		connection.wasConnected = true
		// The scanned code is used up. Do not show it after a lost connection.
		connection.qrCodeString = ""
		connection.mu.Unlock()
		go func() {
			whatsapp_config.WhatsappNumberConfigMap.SetJID(connection.Token, jid)
			whatsapp_config.WhatsappNumberConfigMap.Save()
		}()
		levellog.Infof("[whatsapp] %s login successful", number)
	case *events.Disconnected:
		connection.markReconnecting()
		levellog.Warnf("[whatsapp] %s: connection lost", maskToken(connection.Token))
	case events.PermanentDisconnect:
		// Replaced by another program, banned, outdated or refused.
		// LoggedOut is one of these too and is handled above.
		reason := v.PermanentDisconnectDescription()
		connection.markStopped(reason)
		levellog.Errorf("[whatsapp] %s: stopped by WhatsApp: %s", maskToken(connection.Token), reason)
	case *events.OfflineSyncPreview:
		connection.setSyncFinished(false)
	case *events.OfflineSyncCompleted:
		connection.setSyncFinished(true)
	case *events.Receipt:
		if levellog.DebugOn() {
			receipt, _ := json.Marshal(v)
			levellog.Debugf("[whatsapp] receipt from %s: %s", v.Chat.User, receipt)
		}
	default:
		levellog.Debugf("[whatsapp] event %T", v)
	}
}

// SendTextMessage sends msg to every number in to and returns the message id
// per number.
func (connection *WhatsappConnection) SendTextMessage(ctx context.Context, to []string, msg string) SendResults {
	client := connection.sender()
	defer client.finish()
	return sendTextWith(ctx, client, to, msg)
}

func sendTextWith(ctx context.Context, client mediaClient, to []string, msg string) SendResults {
	response := make(SendResults, len(to))
	for _, number := range to {
		response[number] = SendResult{}
		IsOnWhatsappCheck, err := client.IsOnWhatsApp(ctx, []string{"+" + number})
		if err != nil || len(IsOnWhatsappCheck) == 0 {
			AppendToOutPutFile(fmt.Sprintf("%s,false,Something Went Wrong or Number Not On Whatsapp %#v\n", number, err))
			continue
		}
		NumberOnWhatsapp := IsOnWhatsappCheck[0]
		if !NumberOnWhatsapp.IsIn {
			AppendToOutPutFile(fmt.Sprintf("%s,false,Number %s Not On Whatsapp\n", number, number))
			continue
		}
		targetJID := NumberOnWhatsapp.JID
		levellog.Debugf("sending Text To %s", number)
		if len(msg) == 0 {
			continue
		}
		sent, err := client.SendMessage(ctx, targetJID, &waE2E.Message{
			Conversation: proto.String(msg),
		})
		if err != nil {
			AppendToOutPutFile(fmt.Sprintf("%s,false,Error While Sending Text %#v\n", number, err))
			response[number] = failedSend(sent, err)
			continue
		}
		response[number] = SendResult{ID: sent.ID}
	}
	return response
}

func (connection *WhatsappConnection) SendMediaFileFromURLs(ctx context.Context, to []string, mediaURL []string, msg string) {
	for i, url := range mediaURL {
		if ctx.Err() != nil {
			return
		}
		connection.SendMediaFileFromURL(ctx, to, url, "", msg)
		if i < len(mediaURL)-1 && !sleepCtx(ctx, mediaURLsDelay) {
			return
		}
	}
}

// mediaURLsDelay is the pause between files in SendMediaFileFromURLs.
var mediaURLsDelay = 2 * time.Second

// sleepCtx waits for d or until ctx is done. It reports whether the full
// duration elapsed.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// SendMediaFileFromURL fetches a media file from a HTTP/HTTPS URL and sends it.
func (connection *WhatsappConnection) SendMediaFileFromURL(ctx context.Context, to []string, mediaURL string, fileName string, msg string) SendResults {
	bytesData, extractedFileName, err := whatsapp_functions.FetchFileFromURL(ctx, mediaURL)
	if err != nil {
		AppendToOutPutFile(fmt.Sprintf("false,Error While Downloading File From Web URL %#v\n", err))
		return nil
	}
	if fileName == "" {
		fileName = extractedFileName
	}
	if fileName == "" {
		fileName = "file"
	}
	return connection.sendMediaFile(ctx, to, bytesData, fileName, msg)
}

func (connection *WhatsappConnection) SendMediaFileBase64(ctx context.Context, to []string, base64Data string, fileName string, msg string) SendResults {
	bytesData, err := base64.StdEncoding.DecodeString(base64Data)
	if err != nil {
		AppendToOutPutFile(fmt.Sprintf("false,Error While Reading File %#v\n", err))
		return nil
	}
	return connection.sendMediaFile(ctx, to, bytesData, fileName, msg)
}

func (connection *WhatsappConnection) SendMediaFileWithPath(ctx context.Context, to []string, filePath string, fileName string, msg string) SendResults {
	pdfBytes, err := os.ReadFile(filePath)
	if err != nil {
		AppendToOutPutFile(fmt.Sprintf("false,Error While Reading File %#v\n", err))
		return nil
	}
	return connection.sendMediaFile(ctx, to, pdfBytes, fileName, msg)
}

// mediaClient is the subset of *whatsmeow.Client used to send messages. It
// lets tests drive the send functions with a fake.
type mediaClient interface {
	IsOnWhatsApp(ctx context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error)
	Upload(ctx context.Context, plaintext []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error)
	SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error)
}

func (connection *WhatsappConnection) sendMediaFile(ctx context.Context, to []string, fileByte []byte, fileName string, msg string) SendResults {
	client := connection.sender()
	defer client.finish()
	return sendMediaFileWith(ctx, client, to, fileByte, fileName, msg)
}

// sendMediaFileWith uploads the file once, on the first recipient that is on
// WhatsApp, and sends it to every recipient. Every number in to gets an entry
// in the result. If the upload fails, the remaining recipients are marked not
// sent without another upload attempt. For audio with a text, the id is the
// one of the audio message.
func sendMediaFileWith(ctx context.Context, client mediaClient, to []string, fileByte []byte, fileName string, msg string) SendResults {
	response := make(SendResults, len(to))
	var docProto *waE2E.Message
	var followUpText *waE2E.Message

	for i, number := range to {
		response[number] = SendResult{}
		IsOnWhatsappCheck, err := client.IsOnWhatsApp(ctx, []string{"+" + number})
		if err != nil || len(IsOnWhatsappCheck) == 0 {
			AppendToOutPutFile(fmt.Sprintf("%s,false,Something Went Wrong %#v\n", number, err))
			continue
		}
		NumberOnWhatsapp := IsOnWhatsappCheck[0]
		if !NumberOnWhatsapp.IsIn {
			AppendToOutPutFile(fmt.Sprintf("%s,false,Number %s Not On Whatsapp\n", number, number))
			continue
		}
		targetJID := NumberOnWhatsapp.JID
		levellog.Debugf("sending File To %s", number)

		if docProto == nil {
			docProto, followUpText, err = buildMediaMessage(ctx, client, fileByte, fileName, msg)
			if err != nil {
				// Fail fast: the same bytes would fail again, so do not
				// retry the upload for each remaining recipient.
				AppendToOutPutFile(fmt.Sprintf("%s,false,Error While Uploading %#v\n", number, err))
				for _, rest := range to[i+1:] {
					response[rest] = SendResult{}
				}
				break
			}
		}

		sent, err := client.SendMessage(ctx, targetJID, docProto)
		if err != nil {
			AppendToOutPutFile(fmt.Sprintf("%s,false,Error While Sending File %#v\n", number, err))
			response[number] = failedSend(sent, err)
			continue
		}
		response[number] = SendResult{ID: sent.ID}
		if followUpText != nil {
			if _, err := client.SendMessage(ctx, targetJID, followUpText); err != nil {
				AppendToOutPutFile(fmt.Sprintf("%s,false,Error While Sending Audio Text %#v\n", number, err))
			}
		}
	}
	return response
}

// buildMediaMessage uploads fileByte and returns the message to send. For
// audio, which has no caption field, a non-empty msg is returned as a
// separate text message to send after the audio.
func buildMediaMessage(ctx context.Context, client mediaClient, fileByte []byte, fileName string, msg string) (*waE2E.Message, *waE2E.Message, error) {
	extensionName := utility_functions.GetMime(fileName)
	switch {
	case strings.Contains(extensionName, "image"):
		resp, err := client.Upload(ctx, fileByte, whatsmeow.MediaImage)
		if err != nil {
			return nil, nil, err
		}
		jpegThumbnail, err := imageThumbnail(ctx, fileByte)
		if err != nil {
			AppendToOutPutFile(fmt.Sprintf("%s,false,Error While Generating Thumbnail %#v\n", fileName, err))
		}
		return &waE2E.Message{
			ImageMessage: &waE2E.ImageMessage{
				Caption:       proto.String(msg),
				URL:           &resp.URL,
				Mimetype:      proto.String(extensionName),
				DirectPath:    &resp.DirectPath,
				JPEGThumbnail: jpegThumbnail,
				MediaKey:      resp.MediaKey,
				FileEncSHA256: resp.FileEncSHA256,
				FileSHA256:    resp.FileSHA256,
				FileLength:    &resp.FileLength,
			},
		}, nil, nil
	case strings.Contains(extensionName, "audio"):
		resp, err := client.Upload(ctx, fileByte, whatsmeow.MediaAudio)
		if err != nil {
			return nil, nil, err
		}
		var text *waE2E.Message
		if msg != "" {
			text = &waE2E.Message{Conversation: proto.String(msg)}
		}
		return &waE2E.Message{
			AudioMessage: &waE2E.AudioMessage{
				URL:           &resp.URL,
				Mimetype:      proto.String(extensionName),
				DirectPath:    &resp.DirectPath,
				MediaKey:      resp.MediaKey,
				FileEncSHA256: resp.FileEncSHA256,
				FileSHA256:    resp.FileSHA256,
				FileLength:    &resp.FileLength,
			},
		}, text, nil
	case strings.Contains(extensionName, "video"):
		thumbBytes, _ := videoThumbnail(ctx, fileByte, fileName)
		resp, err := client.Upload(ctx, fileByte, whatsmeow.MediaVideo)
		if err != nil {
			return nil, nil, err
		}
		message := &waE2E.Message{
			VideoMessage: &waE2E.VideoMessage{
				Caption:       proto.String(msg),
				URL:           &resp.URL,
				Mimetype:      proto.String(extensionName),
				DirectPath:    &resp.DirectPath,
				MediaKey:      resp.MediaKey,
				FileEncSHA256: resp.FileEncSHA256,
				FileSHA256:    resp.FileSHA256,
				FileLength:    &resp.FileLength,
			},
		}
		if len(thumbBytes) > 0 {
			message.VideoMessage.JPEGThumbnail = thumbBytes
		}
		return message, nil, nil
	default:
		resp, err := client.Upload(ctx, fileByte, whatsmeow.MediaDocument)
		if err != nil {
			return nil, nil, err
		}
		message := &waE2E.Message{
			DocumentMessage: &waE2E.DocumentMessage{
				Caption:       proto.String(msg),
				URL:           &resp.URL,
				Mimetype:      proto.String(extensionName),
				FileName:      &fileName,
				DirectPath:    &resp.DirectPath,
				MediaKey:      resp.MediaKey,
				FileEncSHA256: resp.FileEncSHA256,
				FileSHA256:    resp.FileSHA256,
				FileLength:    &resp.FileLength,
			},
		}
		thumb, err := documentThumbnail(ctx, fileByte, extensionName)
		if err == nil && len(thumb) > 0 {
			message.DocumentMessage.JPEGThumbnail = thumb
		}
		return message, nil, nil
	}
}

var (
	outPutFileMu sync.Mutex
	// now is the clock used for log rotation. Tests replace it.
	now = time.Now
	// dailyLogName matches the "<midnight-unix>.log.csv" files that the
	// servers put in OutPutFilePath.
	dailyLogName = regexp.MustCompile(`^\d+\.log\.csv$`)
)

// currentOutPutFilePath returns the log file for today. The servers set
// OutPutFilePath once at startup to "<dir>/<midnight-unix>.log.csv"; this
// keeps the directory and recomputes the file name per call, so a long
// running process starts a new file each day. Any other file name is used
// as is.
func currentOutPutFilePath(base string, t time.Time) string {
	if base == "" || !dailyLogName.MatchString(filepath.Base(base)) {
		return base
	}
	midnight := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location()).Unix()
	return filepath.Join(filepath.Dir(base), fmt.Sprintf("%d.log.csv", midnight))
}

// AppendToOutPutFile appends one line to the CSV send log. A failure here must
// not take the server down: callers often run in goroutines, where a panic
// kills the whole process. Errors are logged instead.
func AppendToOutPutFile(text string) {
	outPutFileMu.Lock()
	defer outPutFileMu.Unlock()

	path := currentOutPutFilePath(OutPutFilePath, now())
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		levellog.Errorf("[AppendToOutPutFile] open %q: %v (line: %q)", path, err, text)
		return
	}
	defer f.Close()

	if _, err = f.WriteString(text); err != nil {
		levellog.Errorf("[AppendToOutPutFile] write %q: %v (line: %q)", path, err, text)
	}
}

// maskToken hides most of an API token so it can be logged safely.
func maskToken(token string) string {
	const visible = 4
	if len(token) <= visible {
		return "***"
	}
	return token[:visible] + "***"
}
