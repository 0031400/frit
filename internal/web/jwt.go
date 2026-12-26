package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const tokenTTL = 24 * time.Hour

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

// Claims holds the JWT payload for authenticated web users.
type Claims struct {
	Sub  string `json:"sub"`
	Mode string `json:"mode"`
	Iat  int64  `json:"iat"`
	Exp  int64  `json:"exp"`
}

type jwtSigner struct {
	secret []byte
}

func newJWTSigner(secret string) *jwtSigner {
	if secret != "" {
		return &jwtSigner{secret: []byte(secret)}
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return &jwtSigner{secret: b}
}

func (j *jwtSigner) sign(username, mode string, now time.Time) (string, time.Time, error) {
	exp := now.Add(tokenTTL)
	hdrBytes, err := json.Marshal(jwtHeader{Alg: "HS256", Typ: "JWT"})
	if err != nil {
		return "", time.Time{}, err
	}
	claimsBytes, err := json.Marshal(Claims{
		Sub:  username,
		Mode: mode,
		Iat:  now.Unix(),
		Exp:  exp.Unix(),
	})
	if err != nil {
		return "", time.Time{}, err
	}
	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(hdrBytes) + "." + enc.EncodeToString(claimsBytes)

	mac := hmac.New(sha256.New, j.secret)
	mac.Write([]byte(signingInput))
	sig := enc.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sig, exp, nil
}

func (j *jwtSigner) verify(token string, expectedMode string, now time.Time) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed token")
	}
	enc := base64.RawURLEncoding
	hdrBytes, err := enc.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("invalid header encoding")
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr.Alg != "HS256" {
		return nil, errors.New("unsupported jwt algorithm")
	}

	signingInput := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, j.secret)
	mac.Write([]byte(signingInput))
	expectedSig := mac.Sum(nil)

	gotSig, err := enc.DecodeString(parts[2])
	if err != nil || !hmac.Equal(gotSig, expectedSig) {
		return nil, errors.New("invalid signature")
	}

	claimsBytes, err := enc.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("invalid claims encoding")
	}
	var claims Claims
	if err := json.Unmarshal(claimsBytes, &claims); err != nil {
		return nil, errors.New("invalid claims json")
	}
	if now.Unix() >= claims.Exp {
		return nil, errors.New("token expired")
	}
	if expectedMode != "" && claims.Mode != expectedMode {
		return nil, errors.New("token mode mismatch")
	}
	return &claims, nil
}
