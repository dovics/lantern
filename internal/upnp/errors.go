package upnp

import (
	"errors"
	"fmt"

	"github.com/huin/goupnp/soap"
)

// UPnP error codes observed on the home Huawei optical modem (Phase 0) and in
// the UPnP IGD:1 specification. The modem reports 500 Internal Server Error
// when its 64-entry mapping table is full (instead of 718/728).
const (
	CodeInvalidAction        = 401 // Invalid Action (e.g. GetPortMappingNumberOfEntries unsupported)
	CodeInvalidArgs          = 402
	CodeOutOfSync            = 403
	CodeInvalidConnType      = 501
	CodeTableFull            = 500 // Huawei: mapping table full -> "500 Internal Server Error"
	CodeArrayIndexInvalid    = 713 // GetGenericPortMappingEntry index past the end
	CodeNoSuchEntry          = 714 // GetSpecificPortMappingEntry / DeletePortMapping: no entry
	CodeConflictInMapping    = 718 // standard conflict
	CodeSamePortValues       = 724
	CodeOnlyPermanentLeases  = 725
	CodeNoPortMapsAvailable  = 728 // standard "no port maps available"
	CodeWildCardNotPermitted = 726
)

// UPnPError is a SOAP fault carrying a UPnP errorCode (e.g. 714).
type UPnPError struct {
	Op   string // action name, e.g. "AddPortMapping"
	Code int
	Desc string
	Err  error
}

func (e *UPnPError) Error() string {
	if e.Desc != "" {
		return fmt.Sprintf("UPnP %s failed: code=%d (%s)", e.Op, e.Code, e.Desc)
	}
	if e.Err != nil {
		return fmt.Sprintf("UPnP %s failed: code=%d: %v", e.Op, e.Code, e.Err)
	}
	return fmt.Sprintf("UPnP %s failed: code=%d", e.Op, e.Code)
}

func (e *UPnPError) Unwrap() error { return e.Err }

// AsUPnPError extracts a UPnPError from err, if any.
func AsUPnPError(err error) (*UPnPError, bool) {
	var ue *UPnPError
	if errors.As(err, &ue) {
		return ue, true
	}
	return nil, false
}

// CodeOf returns the UPnP error code carried by err (0, false when err is not
// a UPnP SOAP fault).
func CodeOf(err error) (int, bool) {
	if ue, ok := AsUPnPError(err); ok {
		return ue.Code, true
	}
	return 0, false
}

// IsCode reports whether err is a UPnPError with the given code.
func IsCode(err error, code int) bool {
	ue, ok := AsUPnPError(err)
	return ok && ue.Code == code
}

// IsNoSuchEntry reports whether err is UPnP error 714.
func IsNoSuchEntry(err error) bool { return IsCode(err, CodeNoSuchEntry) }

// IsTableFullVendorError reports whether err is the Huawei table-full fault
// (code 500) or the standard "no port maps available" (728). Note: 718
// ConflictInMapping is NOT table-full (the home modem returns 718 when the
// port is held by another client's mapping) and is classified separately.
func IsTableFullVendorError(err error) bool {
	ue, ok := AsUPnPError(err)
	if !ok {
		return false
	}
	return ue.Code == CodeTableFull || ue.Code == CodeNoPortMapsAvailable
}

// IsUnsupportedAction reports whether err is a 401 Invalid Action fault.
func IsUnsupportedAction(err error) bool { return IsCode(err, CodeInvalidAction) }

// classifySOAPError converts a goupnp SOAP fault into a *UPnPError. Non-SOAP
// errors are returned unchanged.
func classifySOAPError(op string, err error) error {
	if err == nil {
		return nil
	}
	var fault *soap.SOAPFaultError
	if errors.As(err, &fault) {
		ue := &UPnPError{Op: op, Err: err}
		ue.Code = fault.Detail.UPnPError.Errorcode
		ue.Desc = fault.Detail.UPnPError.ErrorDescription
		if ue.Desc == "" {
			ue.Desc = fault.FaultString
		}
		if ue.Code != 0 {
			return ue
		}
	}
	return err
}

// Sentinel errors and typed API errors returned by the Service.
var (
	// ErrNoGateway means discovery found no IGD device whose description is
	// usable and exposes WANIPConnection:1.
	ErrNoGateway = errors.New("upnp: no InternetGatewayDevice with WANIPConnection:1 found")

	// ErrTableFull means the router's mapping table is full (capacity 64 on
	// the home modem) or the router rejected the write for that reason.
	ErrTableFull = errors.New("映射表已满（64 条），请先删除已有映射")

	// ErrMappingNotFound means the requested mapping does not exist.
	ErrMappingNotFound = errors.New("port mapping not found")
)

// ValidationError reports an invalid request field (HTTP 400).
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// ConflictError reports that (protocol, external_port) is occupied by a
// mapping LANtern does not own and overwrite was not confirmed (HTTP 409).
type ConflictError struct {
	Existing PortMapping
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("该端口已有非 LANtern 创建的映射（%s %d → %s:%d，描述 %q）；如需覆盖请设置 overwrite=true",
		e.Existing.Protocol, e.Existing.ExternalPort, e.Existing.InternalIP, e.Existing.InternalPort, e.Existing.Name)
}

// NotOwnedError reports an attempt to delete a mapping that LANtern did not
// create without explicit force=true (HTTP 409).
type NotOwnedError struct {
	Existing PortMapping
}

func (e *NotOwnedError) Error() string {
	return fmt.Sprintf("非 LANtern 创建的映射（%s %d → %s:%d，描述 %q）；如需删除请设置 force=true",
		e.Existing.Protocol, e.Existing.ExternalPort, e.Existing.InternalIP, e.Existing.InternalPort, e.Existing.Name)
}

// RouterError wraps a communication/operation failure against the router's
// IGD (HTTP 502). Detail carries the underlying message for diagnostics.
type RouterError struct {
	Op  string
	Err error
}

func (e *RouterError) Error() string {
	return fmt.Sprintf("路由器 UPnP 操作失败（%s）: %v", e.Op, e.Err)
}

func (e *RouterError) Unwrap() error { return e.Err }

// Detail returns the underlying error message.
func (e *RouterError) Detail() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func asRouterError(op string, err error) error {
	if err == nil {
		return nil
	}
	var re *RouterError
	if errors.As(err, &re) {
		return err
	}
	return &RouterError{Op: op, Err: err}
}
