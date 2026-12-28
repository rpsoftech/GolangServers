package whatsapp_server_apis

import (
	"github.com/gofiber/fiber/v3"
	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	whatsapp_middleware "github.com/rpsoftech/golang-servers/functions/whatsapp/middleware"
)

// messageIDsKey marks a request whose answer carries message ids.
const messageIDsKey = "AnswerWithMessageIDs"

// AddV2Apis adds the version 2 send endpoints. They take the same requests as
// version 1 and answer the WhatsApp message id per number. Version 1 answers
// must not change: projects that use them move to version 2 when they want.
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
// number; version 2 answers the message id, or false when nothing was sent.
func answerSend(c fiber.Ctx, results whatsapp_core.SendResults) error {
	if withIDs, _ := c.Locals(messageIDsKey).(bool); withIDs {
		return c.JSON(results)
	}
	return c.JSON(results.Sent())
}
