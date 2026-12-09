package reolink

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
)

// apiClient talks to the camera's HTTP API. Reolink cameras ship with
// self-signed certificates, and newer firmware redirects plain HTTP to the
// HTTPS root (dropping the /api.cgi path), so we skip verification and never
// follow redirects; a redirect is treated as "try the other scheme".
var apiClient = &http.Client{
	Timeout: 10 * time.Second,
	Transport: &http.Transport{
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // cameras use self-signed certs
		TLSHandshakeTimeout: 5 * time.Second,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type reolinkSession struct {
	scheme  string // "https" or "http"
	baseURL string
	token   string
	expires time.Time
}

var (
	sessionMu sync.Mutex
	sessions  = map[string]*reolinkSession{} // keyed by host|user|pass
	// schemes remembers which scheme last worked per host so re-logins
	// don't have to probe again.
	schemes = map[string]string{}
)

type reolinkCmd struct {
	Cmd    string      `json:"cmd"`
	Action int         `json:"action"`
	Param  interface{} `json:"param"`
}

type reolinkResp struct {
	Cmd   string                 `json:"cmd"`
	Code  int                    `json:"code"`
	Value map[string]interface{} `json:"value"`
	Range map[string]interface{} `json:"range,omitempty"`
	Error *struct {
		Detail          string `json:"detail"`
		RspCode         int    `json:"rspCode"`
		AuthWarningInfo *struct {
			RemainTimes int `json:"remain_times"`
			UnlockTime  int `json:"unlock_time"`
		} `json:"auth_warning_info,omitempty"`
	} `json:"error,omitempty"`
}

type ptzPosition struct {
	Pan  float64
	Tilt float64
	Zoom float64
}

// errSessionInvalid means the camera rejected our token.
var errSessionInvalid = errors.New("reolink session invalid")

// errLoginRejected means the camera rejected the username/password. Retrying
// with the same credentials is pointless and burns the camera's failed-login
// budget (it locks the account after ~10 attempts).
var errLoginRejected = errors.New("login rejected")

// reolinkAPI sends a command to the Reolink HTTP API, re-logging in once if
// the cached session turns out to be stale.
func reolinkAPI(host, user, pass string, commands []reolinkCmd) ([]reolinkResp, error) {
	results, err := reolinkAPIOnce(host, user, pass, commands)
	if err != nil {
		dropSession(host, user, pass)
		if errors.Is(err, errSessionInvalid) {
			return reolinkAPIOnce(host, user, pass, commands)
		}
	}
	return results, err
}

func reolinkAPIOnce(host, user, pass string, commands []reolinkCmd) ([]reolinkResp, error) {
	sess, err := getSession(host, user, pass)
	if err != nil {
		return nil, err
	}

	payload, _ := json.Marshal(commands)

	resp, err := apiClient.Post(
		sess.baseURL+"?token="+sess.token,
		"application/json",
		strings.NewReader(string(payload)),
	)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var results []reolinkResp
	if err := json.Unmarshal(body, &results); err != nil {
		return nil, fmt.Errorf("parse (HTTP %d): %w\nraw: %.200s", resp.StatusCode, err, body)
	}

	for _, r := range results {
		if r.Code != 0 && r.Error != nil && (r.Error.RspCode == -6 || strings.Contains(strings.ToLower(r.Error.Detail), "login")) {
			return nil, fmt.Errorf("%w: %s", errSessionInvalid, r.Error.Detail)
		}
	}

	return results, nil
}

// cameraBaseURL returns scheme://host for the camera, establishing a
// session if necessary so the working scheme is known.
func cameraBaseURL(host, user, pass string) string {
	sess, err := getSession(host, user, pass)
	if err != nil {
		return "http://" + host
	}
	return sess.scheme + "://" + host
}

func sessionKey(host, user, pass string) string {
	return host + "|" + user + "|" + pass
}

func dropSession(host, user, pass string) {
	sessionMu.Lock()
	delete(sessions, sessionKey(host, user, pass))
	sessionMu.Unlock()
}

// fingerprintReolink checks, without credentials, whether host runs the
// Reolink HTTP API: a tokenless command is answered with Reolink's JSON
// "please login first" error. This is not a login attempt, so it does not
// count towards the camera's lockout. Returns an error only if the host could
// not be reached on either scheme (worth retrying later).
func fingerprintReolink(host string) (bool, error) {
	payload, _ := json.Marshal([]reolinkCmd{{Cmd: "GetDevInfo", Action: 0, Param: map[string]any{}}})
	var errs []error
	answered := false
	for _, scheme := range []string{"https", "http"} {
		resp, err := apiClient.Post(scheme+"://"+host+"/api.cgi?cmd=GetDevInfo", "application/json", strings.NewReader(string(payload)))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", scheme, err))
			continue
		}
		answered = true
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()

		var results []reolinkResp
		if json.Unmarshal(body, &results) != nil || len(results) == 0 || results[0].Cmd != "GetDevInfo" {
			continue
		}
		if e := results[0].Error; (e != nil && e.RspCode == -6) || results[0].Code == 0 {
			sessionMu.Lock()
			schemes[host] = scheme
			sessionMu.Unlock()
			return true, nil
		}
	}
	if answered {
		return false, nil
	}
	return false, errors.Join(errs...)
}

func getSession(host, user, pass string) (*reolinkSession, error) {
	key := sessionKey(host, user, pass)

	sessionMu.Lock()
	defer sessionMu.Unlock()

	if sess, ok := sessions[key]; ok && time.Now().Before(sess.expires) {
		return sess, nil
	}

	order := []string{"https", "http"}
	if s, ok := schemes[host]; ok && s == "http" {
		order = []string{"http", "https"}
	}

	var errs []error
	for _, scheme := range order {
		baseURL := fmt.Sprintf("%s://%s/api.cgi", scheme, host)
		token, lease, err := reolinkLogin(baseURL, user, pass)
		if errors.Is(err, errLoginRejected) {
			// The API answered on this scheme; don't spend another failed
			// login on the other one.
			schemes[host] = scheme
			return nil, err
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", scheme, err))
			continue
		}
		// Refresh a minute before the camera-reported lease runs out.
		if lease <= 0 {
			lease = time.Hour
		}
		expires := time.Now().Add(lease - time.Minute)
		sess := &reolinkSession{scheme: scheme, baseURL: baseURL, token: token, expires: expires}
		sessions[key] = sess
		schemes[host] = scheme
		return sess, nil
	}
	return nil, fmt.Errorf("login: %w", errors.Join(errs...))
}

func reolinkLogin(baseURL, user, pass string) (string, time.Duration, error) {
	payload, _ := json.Marshal([]reolinkCmd{{
		Cmd:    "Login",
		Action: 0,
		Param: map[string]any{"User": map[string]any{
			"userName": user,
			"password": pass,
		}},
	}})

	resp, err := apiClient.Post(baseURL+"?cmd=Login", "application/json", strings.NewReader(string(payload)))
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "", 0, fmt.Errorf("redirected to %q", resp.Header.Get("Location"))
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", 0, err
	}

	var results []reolinkResp
	if err := json.Unmarshal(body, &results); err != nil {
		return "", 0, fmt.Errorf("parse login (HTTP %d): %w", resp.StatusCode, err)
	}

	if len(results) == 0 {
		return "", 0, fmt.Errorf("empty login response")
	}
	if e := results[0].Error; e != nil {
		msg := fmt.Sprintf("%s (rspCode %d)", e.Detail, e.RspCode)
		if w := e.AuthWarningInfo; w != nil {
			msg += fmt.Sprintf(", %d attempts left before lockout", w.RemainTimes)
			if w.UnlockTime > 0 {
				msg += fmt.Sprintf(", locked for %ds", w.UnlockTime)
			}
		}
		return "", 0, fmt.Errorf("%w: %s", errLoginRejected, msg)
	}

	token, ok := results[0].Value["Token"]
	if !ok {
		return "", 0, fmt.Errorf("no token in login response: %s", body)
	}

	tokenMap, ok := token.(map[string]interface{})
	if !ok {
		return "", 0, fmt.Errorf("unexpected token format: %s", body)
	}

	name, ok := tokenMap["name"].(string)
	if !ok {
		return "", 0, fmt.Errorf("no token name: %s", body)
	}

	lease := time.Duration(toFloat(tokenMap["leaseTime"])) * time.Second
	return name, lease, nil
}

// getPTZPosition reads the current pan/tilt/zoom from the camera.
func getPTZPosition(host, user, pass string) (ptzPosition, error) {
	results, err := reolinkAPI(host, user, pass, []reolinkCmd{
		{Cmd: "GetPtzCurPos", Action: 0, Param: map[string]interface{}{
			"PtzCurPos": map[string]interface{}{"channel": 0},
		}},
	})
	if err != nil {
		return ptzPosition{}, err
	}

	for _, r := range results {
		if r.Cmd == "GetPtzCurPos" {
			if pos, ok := r.Value["PtzCurPos"].(map[string]interface{}); ok {
				return ptzPosition{
					Pan:  toFloat(pos["Ppos"]),
					Tilt: toFloat(pos["Tpos"]),
					Zoom: toFloat(pos["Zpos"]),
				}, nil
			}
		}
	}

	return ptzPosition{}, fmt.Errorf("no position in response")
}

// reolinkPTZMove sends a directional move command at the given speed.
func reolinkPTZMove(host, user, pass, dir string, speed int) error {
	_, err := reolinkAPI(host, user, pass, []reolinkCmd{
		{Cmd: "PtzCtrl", Action: 0, Param: map[string]interface{}{
			"channel": 0,
			"op":      dir,
			"speed":   speed,
		}},
	})
	return err
}

// reolinkPTZStop stops all PTZ movement.
func reolinkPTZStop(host, user, pass string) {
	_, _ = reolinkAPI(host, user, pass, []reolinkCmd{
		{Cmd: "PtzCtrl", Action: 0, Param: map[string]interface{}{
			"channel": 0,
			"op":      "Stop",
		}},
	})
}

// setAbsoluteZoom sets the optical zoom to an absolute position (0-32).
func setAbsoluteZoom(host, user, pass string, pos int) error {
	_, err := reolinkAPI(host, user, pass, []reolinkCmd{
		{Cmd: "StartZoomFocus", Action: 0, Param: map[string]interface{}{
			"ZoomFocus": map[string]interface{}{
				"channel": 0,
				"op":      "ZoomPos",
				"pos":     pos,
			},
		}},
	})
	return err
}

// getDeviceInfo retrieves manufacturer/model/serial from a Reolink camera.
func getDeviceInfo(host, user, pass string) (manufacturer, model, serial string, err error) {
	results, err := reolinkAPI(host, user, pass, []reolinkCmd{
		{Cmd: "GetDevInfo", Action: 0, Param: map[string]interface{}{}},
	})
	if err != nil {
		return "", "", "", err
	}

	for _, r := range results {
		if r.Cmd == "GetDevInfo" {
			if info, ok := r.Value["DevInfo"].(map[string]interface{}); ok {
				model, _ = info["model"].(string)
				serial, _ = info["serial"].(string)
				return "Reolink", model, serial, nil
			}
		}
	}
	return "Reolink", "", "", nil
}

func toFloat(v interface{}) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	default:
		return 0
	}
}

// Closed-loop PTZ movement (ported from camshi).

const (
	panTolerance  = 50
	tiltTolerance = 50
	gotoTimeout   = 30 * time.Second
)

// waitStablePos polls position until it stops changing. Returns the full
// stable position. If onPosition is non-nil it is called with each
// intermediate reading so the entity pose stays up to date during moves.
func waitStablePos(host, user, pass string, onPosition func(ptzPosition)) ptzPosition {
	var last ptzPosition
	sameCount := 0
	for i := 0; i < 40; i++ {
		time.Sleep(200 * time.Millisecond)
		pos, err := getPTZPosition(host, user, pass)
		if err != nil {
			continue
		}
		if onPosition != nil {
			onPosition(pos)
		}
		if i > 0 && pos.Pan == last.Pan && pos.Tilt == last.Tilt {
			sameCount++
			if sameCount >= 3 {
				return pos
			}
		} else {
			sameCount = 0
		}
		last = pos
	}
	return last
}

// moveAxis moves one PTZ axis toward a target using closed-loop feedback.
// onPosition is called after each intermediate move with the full current position.
// Returns the final position on that axis.
func moveAxis(host, user, pass string, current, target float64,
	dirForSign func(int) string,
	readAxis func(ptzPosition) float64,
	onPosition func(ptzPosition),
	profile speedProfile,
	tolerance float64,
) float64 {
	deadline := time.Now().Add(gotoTimeout)

	for time.Now().Before(deadline) {
		err := target - current
		if math.Abs(err) < tolerance {
			return current
		}

		speed, dur := profile(err)
		sign := 1
		if err < 0 {
			sign = -1
		}
		dir := dirForSign(sign)

		_ = reolinkPTZMove(host, user, pass, dir, speed)
		if dur > 0 {
			time.Sleep(dur)
		}
		reolinkPTZStop(host, user, pass)

		pos := waitStablePos(host, user, pass, onPosition)
		current = readAxis(pos)
	}

	reolinkPTZStop(host, user, pass)
	return current
}

type speedProfile func(float64) (int, time.Duration)

func panSpeedProfile(err float64) (int, time.Duration) {
	dist := math.Abs(err)
	switch {
	case dist > 2000:
		return 32, 1500 * time.Millisecond
	case dist > 1000:
		return 32, 800 * time.Millisecond
	case dist > 500:
		return 16, 400 * time.Millisecond
	case dist > 300:
		return 8, 150 * time.Millisecond
	default:
		return 1, 0
	}
}

func tiltSpeedProfile(err float64) (int, time.Duration) {
	_ = err
	// Single brief nudge at minimum speed. The stop command follows
	// immediately — actual pulse length is bounded by network RTT.
	return 1, 0
}

// encOption is one main-stream resolution the camera offers, with the codecs,
// bit rates and frame rates allowed at it.
type encOption struct {
	Size       string // "2560*1440"
	Width      int
	Height     int
	VTypes     []string // "h264", "h265"
	BitRates   []int
	FrameRates []int
}

func (o encOption) pixels() int { return o.Width * o.Height }

func (o encOption) has(vType string) bool {
	for _, v := range o.VTypes {
		if v == vType {
			return true
		}
	}
	return false
}

// encoderState is a camera's current encoder config (as the camera returned
// it, to be sent back modified) and the main-stream options it allows.
type encoderState struct {
	enc     map[string]any
	options []encOption
}

func (e encoderState) stream(name string) map[string]any {
	m, _ := e.enc[name].(map[string]any)
	return m
}

func getEncoder(host, user, pass string) (encoderState, error) {
	results, err := reolinkAPI(host, user, pass, []reolinkCmd{
		{Cmd: "GetEnc", Action: 1, Param: map[string]any{"channel": 0}},
	})
	if err != nil {
		return encoderState{}, err
	}
	for _, r := range results {
		if r.Cmd != "GetEnc" {
			continue
		}
		if err := cmdError(r); err != nil {
			return encoderState{}, err
		}
		enc, ok := r.Value["Enc"].(map[string]any)
		if !ok {
			return encoderState{}, fmt.Errorf("GetEnc: no Enc in response")
		}
		st := encoderState{enc: enc}
		ranges, _ := r.Range["Enc"].([]any)
		for _, rg := range ranges {
			rm, _ := rg.(map[string]any)
			main, _ := rm["mainStream"].(map[string]any)
			if main == nil {
				continue
			}
			o := encOption{
				Width:      int(toFloat(main["width"])),
				Height:     int(toFloat(main["height"])),
				VTypes:     stringList(main["vType"]),
				BitRates:   intList(main["bitRate"]),
				FrameRates: intList(main["frameRate"]),
			}
			o.Size, _ = main["size"].(string)
			st.options = append(st.options, o)
		}
		return st, nil
	}
	return encoderState{}, fmt.Errorf("GetEnc: no response")
}

// setMainStream switches the main stream to the given option and codec,
// keeping bit rate and frame rate where the option allows them.
func setMainStream(host, user, pass string, st encoderState, opt encOption, vType string) error {
	main := st.stream("mainStream")
	if main == nil {
		return fmt.Errorf("SetEnc: camera reported no main stream")
	}
	next := make(map[string]any, len(main))
	for k, v := range main {
		next[k] = v
	}
	next["size"] = opt.Size
	next["width"] = opt.Width
	next["height"] = opt.Height
	next["vType"] = vType
	next["bitRate"] = closestAllowed(int(toFloat(main["bitRate"])), opt.BitRates)
	next["frameRate"] = closestAllowed(int(toFloat(main["frameRate"])), opt.FrameRates)

	enc := make(map[string]any, len(st.enc))
	for k, v := range st.enc {
		enc[k] = v
	}
	enc["mainStream"] = next

	results, err := reolinkAPI(host, user, pass, []reolinkCmd{
		{Cmd: "SetEnc", Action: 0, Param: map[string]any{"Enc": enc}},
	})
	if err != nil {
		return err
	}
	for _, r := range results {
		if r.Cmd == "SetEnc" {
			return cmdError(r)
		}
	}
	return fmt.Errorf("SetEnc: no response")
}

func cmdError(r reolinkResp) error {
	if r.Code == 0 {
		return nil
	}
	if r.Error != nil {
		return fmt.Errorf("%s: %s (rspCode %d)", r.Cmd, r.Error.Detail, r.Error.RspCode)
	}
	return fmt.Errorf("%s: code %d", r.Cmd, r.Code)
}

// closestAllowed returns want if allowed (or nothing is listed), else the
// largest allowed value not above it, else the smallest allowed value.
func closestAllowed(want int, allowed []int) int {
	if len(allowed) == 0 {
		return want
	}
	best, found := 0, false
	lowest := allowed[0]
	for _, a := range allowed {
		if a == want {
			return want
		}
		if a < want && (!found || a > best) {
			best, found = a, true
		}
		lowest = min(lowest, a)
	}
	if found {
		return best
	}
	return lowest
}

// stringList accepts the camera's "a" or ["a", "b"].
func stringList(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func intList(v any) []int {
	l, _ := v.([]any)
	out := make([]int, 0, len(l))
	for _, x := range l {
		out = append(out, int(toFloat(x)))
	}
	return out
}
