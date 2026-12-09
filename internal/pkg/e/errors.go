package e

import "fmt"

// 统一错误码（code=0 成功；业务错误码见下方）
const (
	CodeOK            = 0
	CodeParamError    = 40001
	CodeUnauthorized  = 40100
	CodeForbidden     = 40300
	CodeNotFound      = 40400
	CodeInternal      = 50000
	CodeChainError    = 50001
	CodeLedgerError   = 50002
	CodeRiskRejected  = 40301
	CodeRiskLimit     = 40302
	CodeStatusInvalid = 40900
	CodeIdempotent    = 40901
)

var codeMsg = map[int]string{
	CodeOK:            "success",
	CodeParamError:    "参数错误",
	CodeUnauthorized:  "未登录或凭证失效",
	CodeForbidden:     "无权限",
	CodeNotFound:      "资源不存在",
	CodeInternal:      "内部错误",
	CodeChainError:    "链上交互异常",
	CodeLedgerError:   "资金台账异常",
	CodeRiskRejected:  "风控拦截",
	CodeRiskLimit:     "风控限额拦截",
	CodeStatusInvalid: "单据状态不允许该操作",
	CodeIdempotent:    "重复请求",
}

// BizError 业务错误，携带统一错误码
type BizError struct {
	Code int
	Msg  string
}

func (b *BizError) Error() string { return fmt.Sprintf("[%d] %s", b.Code, b.Msg) }

// New 构造业务错误
func New(code int, msg string) *BizError {
	if msg == "" {
		msg = codeMsg[code]
	}
	return &BizError{Code: code, Msg: msg}
}

// Newf 构造带格式化文案的业务错误
func Newf(code int, format string, args ...interface{}) *BizError {
	return New(code, fmt.Sprintf(format, args...))
}

// Msg 获取错误码默认文案
func Msg(code int) string { return codeMsg[code] }
