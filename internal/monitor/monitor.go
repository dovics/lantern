// Package monitor owns the liveness probe scheduler, discovery pipeline,
// online history, new-device alerting and network status summary.
//
// The concrete implementation is Service in service.go. UPnP/public-IP
// integration is intentionally isolated behind the StatusProvider interface
// (SetStatusProvider) so the UPnP worker can plug in without touching the
// discovery or probe code.
package monitor
