// Package smswired registers the doctor check sms-wired (ADR 0050 section 14).
//
// The check runs only when spinup.lock holds the pack sms. It reads each Go
// file under api/cmd/ and api/internal/, so wiring in a helper package under
// api/internal/ counts. It reads no variable and no secret.
package smswired
