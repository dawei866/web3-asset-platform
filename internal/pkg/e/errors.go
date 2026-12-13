package e

import "fmt"

// Unified error codes (code=0 means success; business error codes below)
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
	CodeParamError:    "Invalid parameters",
	CodeUnauthorized:  "Not logged in or credentials expired",
	CodeForbidden:     "Permission denied",
	CodeNotFound:      "Resource not found",
	CodeInternal:      "Internal error",
	CodeChainError:    "On-chain interaction error",
	CodeLedgerError:   "Ledger error",
	CodeRiskRejected:  "Rejected by risk control",
	CodeRiskLimit:     "Rejected by risk limit",
	CodeStatusInvalid: "Operation not allowed for the current document status",
	CodeIdempotent:    "Duplicate request",
}

// BizError is a business error carrying a unified error code.
type BizError struct {
	Code int
	Msg  string
}

func (b *BizError) Error() string { return fmt.Sprintf("[%d] %s", b.Code, b.Msg) }

// New constructs a business error.
func New(code int, msg string) *BizError {
	if msg == "" {
		msg = codeMsg[code]
	}
	return &BizError{Code: code, Msg: msg}
}

// Newf constructs a business error with a formatted message.
func Newf(code int, format string, args ...interface{}) *BizError {
	return New(code, fmt.Sprintf(format, args...))
}

// Msg returns the default message for an error code.
func Msg(code int) string { return codeMsg[code] }
