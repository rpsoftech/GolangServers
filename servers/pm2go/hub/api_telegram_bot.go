package hub

import (
	"fmt"
	"net/http"
)

// telegramBotRoutes registers the bot settings routes (admin only: the
// mapping decides who may restart processes from a chat).
func (a *API) telegramBotRoutes(mux *http.ServeMux, admin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/telegram-bot", admin(func(w http.ResponseWriter, r *http.Request) {
		s := LoadBotSettings(a.store)
		if s.Users == nil {
			s.Users = []TelegramUser{}
		}
		writeJSON(w, s)
	}))
	mux.HandleFunc("PUT /api/telegram-bot", admin(a.putTelegramBot))
}

func (a *API) putTelegramBot(w http.ResponseWriter, r *http.Request) {
	if a.tgbot == nil {
		httpErr(w, 503, "the Telegram bot is not running in this hub")
		return
	}
	var s BotSettings
	if !readJSON(w, r, &s) {
		return
	}
	s, err := a.tgbot.Save(s)
	if err != nil {
		a.audit(r, "telegram.bot.update", "", "rejected: "+err.Error(), false)
		httpErr(w, 400, err.Error())
		return
	}
	a.audit(r, "telegram.bot.update", s.DestinationID, fmt.Sprintf("enabled=%v users=%d ttl_s=%d", s.Enabled, len(s.Users), s.TTLSeconds), true)
	writeJSON(w, s)
}
