package railsim

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func hmacHex(secret []byte, ts int64, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(itoa(ts) + "."))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}
