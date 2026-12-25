package auth

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"time"
)

// One-time codes as RFC 6238 has them, with what every authenticator app takes
// for granted: SHA-1, six digits, thirty seconds.
const (
	totpDigits = 6
	totpPeriod = 30
	totpBytes  = 20
)

func totpCode(secret []byte, step int64) string {
	mac := hmac.New(sha1.New, secret)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(step)))
	sum := mac.Sum(nil)
	at := sum[len(sum)-1] & 15
	return fmt.Sprintf("%0*d", totpDigits, binary.BigEndian.Uint32(sum[at:])&0x7fffffff%1_000_000)
}

// totpStep finds the step code is of: now's, or one either way, and later than
// the last one used, so that a code works once.
func totpStep(secret []byte, code string, now time.Time, last int64) (int64, bool) {
	at := now.Unix() / totpPeriod
	for step := at - 1; step <= at+1; step++ {
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, step)), []byte(code)) == 1 && step > last {
			return step, true
		}
	}
	return 0, false
}

// totpText is the secret as an authenticator app takes it typed in.
func totpText(secret []byte) string {
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
}

// totpURI is what the QR code holds. A name too long for it is left out.
func totpURI(secret []byte, user string) string {
	tail := "?secret=" + totpText(secret) + "&issuer=Brine"
	uri := "otpauth://totp/Brine:" + url.PathEscape(user) + tail
	if len(uri) > qrMaxText {
		uri = "otpauth://totp/Brine" + tail
	}
	return uri
}
