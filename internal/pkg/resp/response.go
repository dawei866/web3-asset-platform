package resp

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"web3-asset-platform/internal/pkg/e"
)

// Body is the unified response envelope {"code":int,"msg":"string","data":object|null}.
type Body struct {
	Code int         `json:"code"`
	Msg  string      `json:"msg"`
	Data interface{} `json:"data"`
}

// PageData is a paginated response {"total":int,"list":[]}.
type PageData struct {
	Total int64       `json:"total"`
	List  interface{} `json:"list"`
}

// OK returns a success response.
func OK(c *gin.Context, data interface{}) {
	if data == nil {
		data = nil
	}
	c.JSON(http.StatusOK, Body{Code: e.CodeOK, Msg: "success", Data: data})
}

// Fail returns a business failure response (HTTP 200, distinguished by business code).
func Fail(c *gin.Context, code int, msg string) {
	if msg == "" {
		msg = e.Msg(code)
	}
	c.JSON(http.StatusOK, Body{Code: code, Msg: msg, Data: nil})
}

// Abort terminates the request and returns a response (used by middleware).
func Abort(c *gin.Context, httpStatus, code int, msg string) {
	c.AbortWithStatusJSON(httpStatus, Body{Code: code, Msg: msg, Data: nil})
}
