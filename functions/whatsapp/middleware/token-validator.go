package whatsapp_middleware

import (
	"net"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/rpsoftech/golang-servers/env"
	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	"github.com/rpsoftech/golang-servers/interfaces"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
)

// fiber middleware for jwt
func TokenDecrypter(c fiber.Ctx) error {
	reqHeaders := c.GetReqHeaders()
	tokenString, foundToken := reqHeaders[env.RequestTokenHeaderKey]
	if !foundToken || len(tokenString) != 1 || tokenString[0] == "" {
		// No-token access is opt-in and loopback-only. Behind a reverse proxy
		// on the same host every request is loopback, so keep
		// ALLOW_LOCAL_NO_AUTH=false there.
		if whatsapp_config.Env.ALLOW_LOCAL_NO_AUTH && net.ParseIP(c.IP()).IsLoopback() {
			tokenString = []string{"default"}
		} else {

			c.Locals(interfaces.REQ_LOCAL_ERROR_KEY, &interfaces.RequestError{
				StatusCode: 403,
				Code:       interfaces.ERROR_TOKEN_NOT_BEFORE,
				Message:    "Please Pass Valid Token",
				Name:       "ERROR_TOKEN_NOT_PASSED",
			})
			return c.Next()
		}
	}
	if _, ok := whatsapp_config.WhatsappNumberConfigMap.GetToken(tokenString[0]); !ok {
		c.Locals(interfaces.REQ_LOCAL_ERROR_KEY, &interfaces.RequestError{
			StatusCode: 401,
			Code:       interfaces.ERROR_INVALID_TOKEN,
			Message:    "Invalid Token",
			Name:       "ERROR_INVALID_TOKEN",
		})
	} else {
		// Fiber reuses the memory of a header value for later requests. A
		// connection keeps its token for as long as it lives, so store a copy.
		c.Locals(whatsapp_interfaces.REQ_LOCAL_NUMBER_KEY, strings.Clone(tokenString[0]))
	}
	return c.Next()
}

func AllowOnlyValidTokenMiddleWare(c fiber.Ctx) error {
	jwtRawFromLocal := c.Locals(whatsapp_interfaces.REQ_LOCAL_NUMBER_KEY)
	localError := c.Locals(interfaces.REQ_LOCAL_ERROR_KEY)

	if jwtRawFromLocal == nil {
		if localError != nil {
			err, ok := localError.(*interfaces.RequestError)
			if !ok {
				return &interfaces.RequestError{
					StatusCode: 403,
					Code:       interfaces.ERROR_INTERNAL_SERVER,
					Message:    "Cannot Cast Error Token",
					Name:       "NOT_VALID_DECRYPTED_TOKEN",
				}
			}
			return err
		}
		return &interfaces.RequestError{
			StatusCode: 403,
			Code:       interfaces.ERROR_TOKEN_NOT_PASSED,
			Message:    "Invalid Token or token expired",
			Name:       "ERROR_TOKEN_NOT_PASSED",
		}
	}
	return c.Next()
}

// isLoggedIn reports whether token has a connection that needs no QR scan, also
// while it is offline. Tests replace it.
var isLoggedIn = func(token string) bool {
	connection, ok := whatsapp_core.ConnectionMap.Get(token)
	return ok && connection != nil && connection.IsLoggedIn()
}

// AllowOnlyValidLoggedInWhatsapp refuses a token that has neither a number in
// the config nor a connection that is logged in. Nothing fills in the number
// after a QR scan, so an empty one alone does not mean logged out. Every other
// token passes here, also while it is offline, and the send handlers answer the
// state of its connection.
func AllowOnlyValidLoggedInWhatsapp(c fiber.Ctx) error {
	jwtRawFromLocal := c.Locals(whatsapp_interfaces.REQ_LOCAL_NUMBER_KEY)
	token, ok := jwtRawFromLocal.(string)
	if !ok {
		return &interfaces.RequestError{
			StatusCode: 401,
			Code:       interfaces.ERROR_INVALID_TOKEN,
			Message:    "User Token Not Found",
			Name:       "ERROR_INVALID_TOKEN",
		}
	}
	if value, ok := whatsapp_config.WhatsappNumberConfigMap.GetToken(token); !ok {
		return &interfaces.RequestError{
			StatusCode: 401,
			Code:       interfaces.ERROR_INVALID_TOKEN,
			Message:    "Invalid Token",
			Name:       "ERROR_INVALID_TOKEN",
		}
	} else if value == "" && !isLoggedIn(token) {
		return &interfaces.RequestError{
			StatusCode: 401,
			Code:       interfaces.ERROR_CONNECTION_LOGGED_OUT,
			Message:    "Connection Not Connected Please Login to Whatsapp Account",
			Name:       "ERROR_CONNECTION_LOGGED_OUT",
		}
	}
	return c.Next()
}
