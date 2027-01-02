package adminauth

import "time"

// CodeAt is the TOTP code of secret at now plus d steps (tests compute the code an authenticator app shows).
func CodeAt(secret []byte, now time.Time, d int64) string { return hotp(secret, step(now)+d) }
