package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var rawURL = base64.RawURLEncoding

type Claims struct {
	Issuer    string `json:"iss"`
	Subject   string `json:"sub"`
	TenantID  string `json:"tenantId"`
	ProjectID string `json:"projectId"`
	Scope     string `json:"scope"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

type TokenService struct {
	secret   []byte
	issuer   string
	lifetime time.Duration
}

func NewTokenService(secret string) *TokenService {
	return &TokenService{secret: []byte(secret), issuer: "mianyu-control-plane", lifetime: time.Hour}
}

func (s *TokenService) Issue(subject, tenantID, projectID string, scopes []string, now time.Time) (string, Claims, error) {
	claims := Claims{
		Issuer:    s.issuer,
		Subject:   subject,
		TenantID:  tenantID,
		ProjectID: projectID,
		Scope:     strings.Join(scopes, " "),
		IssuedAt:  now.Unix(),
		ExpiresAt: now.Add(s.lifetime).Unix(),
	}
	headerJSON, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		return "", Claims{}, err
	}
	unsigned := rawURL.EncodeToString(headerJSON) + "." + rawURL.EncodeToString(claimsJSON)
	signature := s.sign(unsigned)
	return unsigned + "." + rawURL.EncodeToString(signature), claims, nil
}

func (s *TokenService) Verify(token string, now time.Time) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, errors.New("malformed token")
	}
	unsigned := parts[0] + "." + parts[1]
	provided, err := rawURL.DecodeString(parts[2])
	if err != nil || !hmac.Equal(provided, s.sign(unsigned)) {
		return Claims{}, errors.New("invalid token signature")
	}
	headerBytes, err := rawURL.DecodeString(parts[0])
	if err != nil {
		return Claims{}, errors.New("invalid token header")
	}
	var header map[string]string
	if err := json.Unmarshal(headerBytes, &header); err != nil || header["alg"] != "HS256" {
		return Claims{}, errors.New("unsupported token algorithm")
	}
	claimsBytes, err := rawURL.DecodeString(parts[1])
	if err != nil {
		return Claims{}, errors.New("invalid token claims")
	}
	var claims Claims
	if err := json.Unmarshal(claimsBytes, &claims); err != nil {
		return Claims{}, errors.New("invalid token claims")
	}
	if claims.Issuer != s.issuer || claims.Subject == "" || claims.TenantID == "" || claims.ProjectID == "" {
		return Claims{}, errors.New("invalid token claims")
	}
	if claims.ExpiresAt <= now.Unix() {
		return Claims{}, errors.New("token expired")
	}
	if claims.IssuedAt > now.Add(time.Minute).Unix() {
		return Claims{}, errors.New("token issued in the future")
	}
	return claims, nil
}

func (c Claims) HasScope(scope string) bool {
	for _, candidate := range strings.Fields(c.Scope) {
		if candidate == scope || candidate == "*" {
			return true
		}
	}
	return false
}

func BearerToken(header string) (string, error) {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
		return "", errors.New("missing or invalid bearer token")
	}
	return parts[1], nil
}

func SecureEqual(left, right string) bool {
	if len(left) != len(right) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

func AllowedScopes(requested string) ([]string, error) {
	allowed := map[string]struct{}{
		"environment:read":    {},
		"environment:write":   {},
		"environment:operate": {},
		"environment:logs":    {},
		"commerce:write":      {},
	}
	if strings.TrimSpace(requested) == "" {
		return []string{"environment:read", "environment:write", "environment:operate", "environment:logs", "commerce:write"}, nil
	}
	scopes := strings.Fields(requested)
	for _, scope := range scopes {
		if _, ok := allowed[scope]; !ok {
			return nil, fmt.Errorf("unsupported scope %q", scope)
		}
	}
	return scopes, nil
}

func (s *TokenService) sign(unsigned string) []byte {
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(unsigned))
	return mac.Sum(nil)
}
