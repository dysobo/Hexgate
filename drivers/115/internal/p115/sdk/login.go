package sdk

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
)

// CookieCheck checks the cookie status and will not logout of other devices.
func (c *Pan115Client) CookieCheck() error {
	result := struct {
		State bool `json:"state"`
	}{}
	req := c.NewRequest().
		SetQueryParam("_", NowMilli().String()).
		SetResult(&result)

	resp, err := req.Get(ApiStatusCheck)
	if err != nil {
		return fmt.Errorf("cookie check request failed: %w", err)
	}
	if resp.StatusCode() == http.StatusForbidden || resp.StatusCode() == http.StatusUnauthorized {
		return ErrBadCookie
	}
	if !result.State {
		return ErrBadCookie
	}
	return nil
}

// LoginCheck checks the login status and will logout of other devices.
func (c *Pan115Client) LoginCheck() error {
	result := LoginResp{}
	req := c.NewRequest().
		SetQueryParam("_", NowMilli().String()).
		SetResult(&result)
	resp, err := req.Get(ApiLoginCheck)
	if err = CheckErr(err, &result, resp); err != nil {
		return err
	}
	c.UserID = result.Data.UserID
	return nil
}

// ImportCredential import uid, cid, seid
func (c *Pan115Client) ImportCredential(cr *Credential) *Pan115Client {
	cookies := map[string]string{
		CookieNameUid:  cr.UID,
		CookieNameCid:  cr.CID,
		CookieNameSeid: cr.SEID,
		CookieNameKid:  cr.KID,
	}
	c.ImportCookies(cookies, CookieDomain115)
	if userID := userIDFromUID(cr.UID); userID > 0 {
		c.UserID = userID
	}
	return c
}

func (c *Pan115Client) ImportCookies(cookies map[string]string, domains ...string) {
	for _, domain := range domains {
		c.importCookies(cookies, domain, "/")
	}
}

func (c *Pan115Client) importCookies(cookies map[string]string, domain string, path string) {
	// Make a dummy URL for saving cookie
	url := &neturl.URL{
		Scheme: "https",
		Path:   "/",
	}
	if domain[0] == '.' {
		url.Host = "www" + domain
	} else {
		url.Host = domain
	}
	// Prepare cookies
	cks := make([]*http.Cookie, 0, len(cookies))
	for name, value := range cookies {
		cookie := &http.Cookie{
			Name:     name,
			Value:    value,
			Domain:   domain,
			Path:     path,
			HttpOnly: true,
		}
		cks = append(cks, cookie)
	}
	// Save cookies
	c.SetCookies(cks...)
}

type Credential struct {
	UID  string `json:"UID"`
	CID  string `json:"CID"`
	SEID string `json:"SEID"`
	KID  string `json:"KID"`
}

// FromCookie get uid, cid, seid from cookie string
func (cr *Credential) FromCookie(cookie string) error {
	items := strings.Split(cookie, ";")
	if len(items) < 3 {
		return errors.Wrap(ErrBadCookie, "number of cookie paris < 3")
	}

	cookieMap := map[string]string{}
	for _, item := range items {
		pairs := strings.SplitN(strings.TrimSpace(item), "=", 2)
		if len(pairs) != 2 {
			continue
		}
		key := strings.TrimSpace(pairs[0])
		value := strings.TrimSpace(pairs[1])
		if key == "" || value == "" {
			continue
		}
		cookieMap[strings.ToUpper(key)] = value
	}
	cr.UID = cookieMap["UID"]
	cr.CID = cookieMap["CID"]
	cr.SEID = cookieMap["SEID"]
	cr.KID = cookieMap["KID"]
	// No need to verify the KID for those old cookies that are still available.
	if cr.CID == "" || cr.UID == "" || cr.SEID == "" {
		return errors.Wrap(ErrBadCookie, "bad cookie, miss UID, CID or SEID")
	}
	return nil
}

// Cookie return cookie format
func (cr *Credential) Cookie() string {
	return fmt.Sprintf("UID=%s;CID=%s;SEID=%s;KID=%s", cr.UID, cr.CID, cr.SEID, cr.KID)
}

func userIDFromUID(uid string) int64 {
	return ParseUserIDFromUID(uid)
}

// ParseUserIDFromUID extracts the numeric 115 user ID prefix from a Cookie UID value (e.g. "123456_A1_...").
func ParseUserIDFromUID(uid string) int64 {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return 0
	}
	userIDPart := uid
	if prefix, _, ok := strings.Cut(uid, "_"); ok {
		userIDPart = prefix
	}
	userID, err := strconv.ParseInt(strings.TrimSpace(userIDPart), 10, 64)
	if err != nil || userID <= 0 {
		return 0
	}
	return userID
}

// ParseSSOEntFromUID extracts the terminal/device ssoent segment from a Cookie UID value (e.g. "123456_A1_..." -> "A1").
func ParseSSOEntFromUID(uid string) string {
	uid = strings.TrimSpace(uid)
	parts := strings.Split(uid, "_")
	if len(parts) < 2 {
		return ""
	}
	return strings.ToUpper(strings.TrimSpace(parts[1]))
}

// GetUser get user information
func (c *Pan115Client) GetUser() (*UserInfo, error) {
	result := UserInfoResp{}
	req := c.NewRequest().
		SetQueryParam("_", Now().String()).
		SetResult(&result)
	resp, err := req.Get(ApiUserInfo)
	return &result.UserInfo, CheckErr(err, &result, resp)
}

type SignInResp struct {
	BasicResp
	Data SignInData `json:"data"`
}

type SignInData struct {
	IsSign  StringInt `json:"is_sign"`
	Points  StringInt `json:"points"`
	Message string    `json:"message"`
}

func (d *SignInData) UnmarshalJSON(b []byte) error {
	type signInData SignInData
	var data signInData
	if err := json.Unmarshal(b, &data); err != nil {
		return err
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		*d = SignInData(data)
		return nil
	}

	data.Points = rawSignInPointsNum(raw["points_num"])
	data.Message = firstRawString(raw, data.Message, "message", "msg", "error")

	*d = SignInData(data)
	return nil
}

func rawSignInPointsNum(raw json.RawMessage) StringInt {
	if len(raw) == 0 || string(raw) == "null" {
		return 0
	}
	var points StringInt
	if err := json.Unmarshal(raw, &points); err == nil {
		return points
	}
	return 0
}

func (c *Pan115Client) SignIn() (*SignInData, error) {
	result := SignInResp{}
	if c.UserID <= 0 {
		userInfo, err := c.GetUser()
		if err != nil {
			return nil, fmt.Errorf("get user id for sign in failed: %w", err)
		}
		c.UserID = userInfo.UserID
	}

	tokenTime := time.Now().Unix()
	tokenRaw := fmt.Sprintf("%d-Points_Sign@#115-%d", c.UserID, tokenTime)
	tokenSum := sha1.Sum([]byte(tokenRaw))
	req := c.NewRequest().
		SetHeader("Content-Type", "application/x-www-form-urlencoded").
		SetHeader("Origin", "https://proapi.115.com").
		SetHeader("Referer", "https://proapi.115.com/").
		SetFormData(map[string]string{
			"token":      hex.EncodeToString(tokenSum[:]),
			"token_time": strconv.FormatInt(tokenTime, 10),
		}).
		SetResult(&result)
	resp, err := req.Post(ApiPointsSignIn)
	if err != nil {
		return nil, fmt.Errorf("sign in request failed: %w", err)
	}
	if resp.StatusCode() == http.StatusForbidden || resp.StatusCode() == http.StatusUnauthorized {
		return nil, ErrBadCookie
	}
	if !result.State {
		if result.Errno != 0 {
			return nil, GetErr(int(result.Errno), result.Error)
		}
		if result.Data.IsSign == 1 {
			return &SignInData{
				IsSign:  result.Data.IsSign,
				Points:  result.Data.Points,
				Message: result.Error,
			}, nil
		}
		errMsg := result.Error
		if errMsg == "" {
			errMsg = "签到失败"
		}
		return nil, errors.New(errMsg)
	}
	return &result.Data, nil
}
