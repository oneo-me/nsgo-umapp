package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// cloudEndpoint is the API of Umami Cloud.
const cloudEndpoint = "https://api.umami.is/v1"

// client calls the Umami API, of Umami Cloud or of a server of one's own,
// with an API key.
type client struct {
	endpoint string // without a trailing slash, as https://api.umami.is/v1
	key      string
	http     *http.Client
	// ownServer is set once an answer says it comes from Umapp's own server, which has no Umami dashboard.
	ownServer atomic.Bool
}

// hasDashboard reports whether the server has Umami's own interface to open a website in: false once it answered as Umapp's server.
func (cl *client) hasDashboard() bool { return !cl.ownServer.Load() }

func newClient(endpoint, key string) *client {
	return &client{
		endpoint: strings.TrimRight(strings.TrimSpace(endpoint), "/"),
		key:      strings.TrimSpace(key),
		http:     &http.Client{Timeout: 20 * time.Second},
	}
}

// apiError is a response other than 2xx.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string {
	switch e.status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "The API key was rejected."
	case http.StatusNotFound:
		return "Nothing found at this endpoint."
	case http.StatusTooManyRequests:
		return "Too many requests. Try again in a minute."
	}
	if e.msg != "" {
		return e.msg
	}
	return fmt.Sprintf("The server answered %d.", e.status)
}

func (cl *client) get(ctx context.Context, path string, q url.Values, out any) error {
	return cl.call(ctx, http.MethodGet, path, q, nil, out)
}

// call sends a request of method to path, with in as its JSON body unless it is nil, and decodes the answer into out.
func (cl *client) call(ctx context.Context, method, path string, q url.Values, in, out any) error {
	u := cl.endpoint + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var reqBody io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(b)
	}
	req, err := apiRequest(ctx, method, u, reqBody)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// Umami takes a bearer token; Umami Cloud's first API took this header.
	req.Header.Set("Authorization", "Bearer "+cl.key)
	req.Header.Set("x-umami-api-key", cl.key)
	res, err := cl.http.Do(req)
	if err == nil && res.Header.Get("X-Umapp-Server") != "" {
		cl.ownServer.Store(true)
	}
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && ue.Timeout() {
			return errors.New("The server took too long to answer.")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Couldn't reach the server.")
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		e := &apiError{status: res.StatusCode}
		var m struct {
			Message string `json:"message"`
			Error   any    `json:"error"`
		}
		if json.Unmarshal(body, &m) == nil {
			e.msg = m.Message
		}
		return e
	}
	// A deletion may answer with no body at all, as some Umami servers do.
	if out == nil || method == http.MethodDelete && len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("The server's answer isn't Umami's.")
	}
	return nil
}

// website is one of the account's websites.
type website struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Domain string `json:"domain"`
	// AutoTrack is set by Umapp's server for a website it tracks through its Cloudflare routes, which needs no tracker embedded; Umami never sets it.
	AutoTrack bool `json:"autoTrack,omitempty"`
	// acct is the ID of the account the app read the website from.
	acct string
}

// websites returns every website the key can see, its teams' included.
func (cl *client) websites(ctx context.Context) ([]website, error) {
	var all []website
	for page := 1; ; page++ {
		var res struct {
			Data     []website `json:"data"`
			Count    int       `json:"count"`
			PageSize int       `json:"pageSize"`
		}
		q := url.Values{"page": {strconv.Itoa(page)}, "pageSize": {"100"}, "includeTeams": {"true"}}
		if err := cl.get(ctx, "/websites", q, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Data...)
		if len(res.Data) == 0 || len(all) >= res.Count || page >= 20 {
			return all, nil
		}
	}
}

// addWebsite adds a website of domain, named name, to the account, as Umami and Umapp's server both take it.
func (cl *client) addWebsite(ctx context.Context, name, domain string) (website, error) {
	var w website
	err := cl.call(ctx, http.MethodPost, "/websites", nil, map[string]string{"name": name, "domain": domain}, &w)
	if err == nil && w.ID == "" {
		err = errors.New("The server's answer isn't Umami's.")
	}
	return w, err
}

// updateWebsite renames website id and sets its domain, as Umami's POST /websites/:id and Umapp's server both take it.
func (cl *client) updateWebsite(ctx context.Context, id, name, domain string) (website, error) {
	var w website
	err := cl.call(ctx, http.MethodPost, "/websites/"+url.PathEscape(id), nil, map[string]string{"name": name, "domain": domain}, &w)
	if err == nil && w.ID == "" {
		err = errors.New("The server's answer isn't Umami's.")
	}
	return w, err
}

// cloudflareSites are the websites of the Cloudflare accounts, which only Umapp's server lists.
func (cl *client) cloudflareSites(ctx context.Context) ([]cfSite, error) {
	var out struct {
		Sites []cfSite `json:"sites"`
	}
	err := cl.get(ctx, "/cloudflare", nil, &out)
	var ae *apiError
	if errors.As(err, &ae) && ae.status == http.StatusNotImplemented {
		return nil, errNoCloudflare
	}
	return out.Sites, err
}

// trackSite adds the website of a Cloudflare account's domain, which Umapp's server then tracks with nothing to embed.
func (cl *client) trackSite(ctx context.Context, domain string) (website, error) {
	var w website
	err := cl.call(ctx, http.MethodPost, "/cloudflare/sites", nil, map[string]string{"domain": domain}, &w)
	if err == nil && w.ID == "" {
		err = errors.New("The server's answer isn't Umapp's.")
	}
	return w, err
}

// deleteWebsite deletes website id and its statistics, returning what Umapp's server could not undo on Cloudflare for it, such as routes it failed to remove.
func (cl *client) deleteWebsite(ctx context.Context, id string) (warning string, err error) {
	var out struct {
		Warning string `json:"warning"`
	}
	err = cl.call(ctx, http.MethodDelete, "/websites/"+url.PathEscape(id), nil, nil, &out)
	return out.Warning, err
}

// num decodes a count however the server writes it: a number, a string (as
// Postgres's bigints come), or {"value": n} as Umami 2 wrote stats.
type num float64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "null" || s == "" {
		*n = 0
		return nil
	}
	if b[0] == '{' {
		var v struct {
			Value num `json:"value"`
		}
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*n = v.Value
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*n = num(f)
	return nil
}

// stats are a website's totals over a range.
type stats struct {
	Pageviews num `json:"pageviews"`
	Visitors  num `json:"visitors"`
	Visits    num `json:"visits"`
	Bounces   num `json:"bounces"`
	Totaltime num `json:"totaltime"` // seconds
}

// bounceRate is the share of visits that saw one page, from 0 to 1.
func (s stats) bounceRate() float64 {
	if s.Visits == 0 {
		return 0
	}
	return min(1, float64(s.Bounces)/float64(s.Visits))
}

// visitDuration is the time an average visit lasted.
func (s stats) visitDuration() time.Duration {
	if s.Visits == 0 {
		return 0
	}
	return time.Duration(float64(s.Totaltime) / float64(s.Visits) * float64(time.Second))
}

// stats returns a website's totals over [from, to] and over the range
// before it, of the same length, of the events tagged tag, or all of them
// when it is empty.
func (cl *client) stats(ctx context.Context, id string, from, to time.Time, tag string) (cur, prev stats, err error) {
	var raw map[string]json.RawMessage
	if err := cl.get(ctx, "/websites/"+url.PathEscape(id)+"/stats", rangeQuery(from, to, tag), &raw); err != nil {
		return cur, prev, err
	}
	b, _ := json.Marshal(raw)
	if err := json.Unmarshal(b, &cur); err != nil {
		return cur, prev, err
	}
	if c, ok := raw["comparison"]; ok {
		// Umami 3: the previous range's totals beside the current ones.
		err = json.Unmarshal(c, &prev)
		return cur, prev, err
	}
	// Umami 2: {"pageviews": {"value": 10, "prev": 8}, ...}
	var old map[string]struct {
		Prev num `json:"prev"`
	}
	if json.Unmarshal(b, &old) == nil {
		prev = stats{
			Pageviews: old["pageviews"].Prev,
			Visitors:  old["visitors"].Prev,
			Visits:    old["visits"].Prev,
			Bounces:   old["bounces"].Prev,
			Totaltime: old["totaltime"].Prev,
		}
	}
	return cur, prev, nil
}

// active returns how many people are on a website now: in the last five
// minutes.
func (cl *client) active(ctx context.Context, id string) (int, error) {
	var res struct {
		Visitors *num `json:"visitors"`
		X        *num `json:"x"` // Umami 2
	}
	if err := cl.get(ctx, "/websites/"+url.PathEscape(id)+"/active", nil, &res); err != nil {
		return 0, err
	}
	switch {
	case res.Visitors != nil:
		return int(*res.Visitors), nil
	case res.X != nil:
		return int(*res.X), nil
	}
	return 0, nil
}

// point is a value of a series, at a time the server formats.
type point struct {
	X string `json:"x"`
	Y num    `json:"y"`
}

// series returns the pageviews and the visitors of a website in each unit
// of time from from to to, in the time zone tz, of the events tagged tag
// when it is set. Units without any are missing.
func (cl *client) series(ctx context.Context, id string, from, to time.Time, unit, tz, tag string) (views, visitors []point, err error) {
	q := rangeQuery(from, to, tag)
	q.Set("unit", unit)
	if tz != "" {
		q.Set("timezone", tz)
	}
	var res struct {
		Pageviews []point `json:"pageviews"`
		Sessions  []point `json:"sessions"`
	}
	if err := cl.get(ctx, "/websites/"+url.PathEscape(id)+"/pageviews", q, &res); err != nil {
		return nil, nil, err
	}
	return res.Pageviews, res.Sessions, nil
}

// metric is a value of a breakdown, as a page and its views.
type metric struct {
	X string `json:"x"`
	Y num    `json:"y"`
}

// metrics returns the top values of a breakdown: "path", "referrer",
// "country", "tag" and so on, of the events tagged tag when it is set.
func (cl *client) metrics(ctx context.Context, id, kind string, from, to time.Time, limit int, tag string) ([]metric, error) {
	q := rangeQuery(from, to, tag)
	q.Set("type", kind)
	q.Set("limit", strconv.Itoa(limit))
	var res []metric
	err := cl.get(ctx, "/websites/"+url.PathEscape(id)+"/metrics", q, &res)
	var ae *apiError
	if kind == "path" && errors.As(err, &ae) && ae.status == http.StatusBadRequest {
		// Umami 2 named it "url".
		return cl.metrics(ctx, id, "url", from, to, limit, tag)
	}
	return res, err
}

// rangeQuery asks for [from, to], and for the events tagged tag when it
// is set.
func rangeQuery(from, to time.Time, tag string) url.Values {
	q := url.Values{
		"startAt": {strconv.FormatInt(from.UnixMilli(), 10)},
		"endAt":   {strconv.FormatInt(to.UnixMilli(), 10)},
	}
	if tag != "" {
		q.Set("tag", tag)
	}
	return q
}

// trackingCode is the script tag a site embeds to count its visitors on the server at endpoint: Umami Cloud's script, or the one a server of one's own serves beside its /api, as Umami and Umapp's server both do.
func trackingCode(endpoint, id string) string {
	src := "https://cloud.umami.is/script.js"
	if u, err := url.Parse(strings.TrimRight(endpoint, "/")); err == nil && u.Host != "" && u.Host != "api.umami.is" {
		src = u.Scheme + "://" + u.Host + strings.TrimSuffix(u.Path, "/api") + "/script.js"
	}
	return fmt.Sprintf(`<script defer src="%s" data-website-id="%s"></script>`, src, id)
}

// dashboardURL is where a website's page is in Umami's own interface.
func dashboardURL(endpoint, id string) string {
	u, err := url.Parse(strings.TrimRight(endpoint, "/"))
	if err != nil || u.Host == "" {
		return ""
	}
	if u.Host == "api.umami.is" {
		return "https://cloud.umami.is/websites/" + id
	}
	u.Path = strings.TrimSuffix(u.Path, "/api")
	return u.String() + "/websites/" + id
}
