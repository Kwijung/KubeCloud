package httpapi

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strings"
	"time"
)

// Failed logins are counted per user ID, so anybody can lock a user out by failing on purpose. A browser that has
// logged in as the user before therefore has a count of its own, and is told by a cookie:
// https://owasp.org/www-community/Slow_Down_Online_Guessing_Attacks_with_Device_Cookies
//
// The cookie only picks the count. It lets nobody in without the password.
const (
	browserCookie   = "fjord_browser"
	browserIsKnown  = 180 * 24 * time.Hour
	browserAuthPath = "/api/v1/auth"
)

// signBrowser signs with the hash of the user's password. That is a secret of the server with a random salt in it, so
// no other key is needed, and a new password ends the cookies from before.
func signBrowser(userID, passwordHash, nonce string) string {
	mac := hmac.New(sha256.New, []byte(passwordHash))
	mac.Write([]byte("fjord known browser\n" + userID + "\n" + nonce))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// rememberBrowser lets the browser be known as one the user has logged in with.
func (a *accounts) rememberBrowser(w http.ResponseWriter, userID, passwordHash string) {
	nonce := rand.Text()
	cookie := a.cookie(nonce + "." + signBrowser(userID, passwordHash, nonce))
	cookie.Name, cookie.Path, cookie.MaxAge = browserCookie, browserAuthPath, int(browserIsKnown/time.Second)
	http.SetCookie(w, cookie)
}

// knownBrowser returns what a browser's failed logins are counted under, or "" when the user has not logged in with it
// or has another password since.
func knownBrowser(r *http.Request, userID, passwordHash string) string {
	cookie, err := r.Cookie(browserCookie)
	if err != nil || passwordHash == "" {
		return ""
	}
	nonce, signature, _ := strings.Cut(cookie.Value, ".")
	if !hmac.Equal([]byte(signature), []byte(signBrowser(userID, passwordHash, nonce))) {
		return ""
	}
	return "browser " + nonce // no user ID has a space
}
