package whatsapp_server_apis

import (
	"github.com/gofiber/fiber/v3"
	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	whatsapp_middleware "github.com/rpsoftech/golang-servers/functions/whatsapp/middleware"
)

// messageIDsKey marks a request whose answer carries message ids.
const messageIDsKey = "AnswerWithMessageIDs"

// AddV2Apis adds the version 2 send endpoints. They take the same requests as
// version 1, plus an optional thumbnail for media (thumbnail.go), and answer the
// WhatsApp message id per number. Version 1 answers must not change: projects
// that use them move to version 2 when they want.
func AddV2Apis(app fiber.Router) {
	addV2Sends(app.Group("", whatsapp_middleware.AllowOnlyValidLoggedInWhatsapp))
}

func addV2Sends(router fiber.Router) {
	router.Use(func(c fiber.Ctx) error {
		c.Locals(messageIDsKey, true)
		return c.Next()
	})
	router.Post("/send_message", SendMessage)
	router.Post("/send_media", SendMediaFile)
	router.Post("/send_media_64", SendMediaFileWithBase64)
	router.Post("/send_media_url", SendMediaFileWithWebLink)
}

// answerSend writes the result of a send. Version 1 answers true or false per
// number; version 2 answers the message id, false when nothing was sent, or an
// object with the id when WhatsApp did not confirm the message.
func answerSend(c fiber.Ctx, results whatsapp_core.SendResults) error {
	if answersMessageIDs(c) {
		return c.JSON(results)
	}
	return c.JSON(results.Sent())
}

// answersMessageIDs reports whether c is a version 2 request.
func answersMessageIDs(c fiber.Ctx) bool {
	withIDs, _ := c.Locals(messageIDsKey).(bool)
	return withIDs
}
