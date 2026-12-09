package resp

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"web3-asset-platform/internal/pkg/e"
)

// Body 统一返回体 {"code":int,"msg":"string","data":object|null}
type Body struct {
	Code int         `json:"code"`
	Msg  string      `json:"msg"`
	Data interface{} `json:"data"`
}

// PageData 分页返回 {"total":int,"list":[]}
type PageData struct {
	Total int64       `json:"total"`
	List  interface{} `json:"list"`
}

// OK 成功返回
func OK(c *gin.Context, data interface{}) {
	if data == nil {
		data = nil
	}
	c.JSON(http.StatusOK, Body{Code: e.CodeOK, Msg: "success", Data: data})
}

// Fail 业务失败返回（http 200，业务码区分）
func Fail(c *gin.Context, code int, msg string) {
	if msg == "" {
		msg = e.Msg(code)
	}
	c.JSON(http.StatusOK, Body{Code: code, Msg: msg, Data: nil})
}

// Abort 终止请求并返回（用于中间件）
func Abort(c *gin.Context, httpStatus, code int, msg string) {
	c.AbortWithStatusJSON(httpStatus, Body{Code: code, Msg: msg, Data: nil})
}
