package main

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo/core"
)

// source is what the app reads from Umami, and the websites it adds: *client, or a fake in tests.
type source interface {
	websites(ctx context.Context) ([]website, error)
	stats(ctx context.Context, id string, from, to time.Time, tag string) (cur, prev stats, err error)
	active(ctx context.Context, id string) (int, error)
	series(ctx context.Context, id string, from, to time.Time, unit, tz, tag string) (views, visitors []point, err error)
	metrics(ctx context.Context, id, kind string, from, to time.Time, limit int, tag string) ([]metric, error)
	addWebsite(ctx context.Context, name, domain string) (website, error)
	updateWebsite(ctx context.Context, id, name, domain string) (website, error)
	// deleteWebsite deletes a website, returning a warning when Umapp's server deleted it but left something of it on Cloudflare.
	deleteWebsite(ctx context.Context, id string) (warning string, err error)
	// hasDashboard reports whether the server has Umami's interface to open a website in.
	hasDashboard() bool
	// cloudflareSites are the websites of the Cloudflare accounts Umapp's server can add with nothing to embed; errNoCloudflare when it has no token for them.
	cloudflareSites(ctx context.Context) ([]cfSite, error)
	// trackSite adds the website of a Cloudflare account's domain, tracked from then on.
	trackSite(ctx context.Context, domain string) (website, error)
}

// cfSite is a website of the Cloudflare accounts, as Umapp's server lists them.
type cfSite struct {
	Domain      string `json:"domain"`
	Account     string `json:"account"`
	Tracked     bool   `json:"tracked"`
	Unavailable string `json:"unavailable"`
}

// errNoAccount says the account a website was read from is gone.
var errNoAccount = errors.New("no such account")

// errNoCloudflare says Umapp's server has no Cloudflare token to list the accounts' websites with.
var errNoCloudflare = errors.New("no Cloudflare token")

// span is a range of time the app shows, with its buckets.
type span struct {
	label string // in the range control
	long  string // in sentences: "vs. previous 7 days"
	hours bool   // buckets of an hour, or of a day
	n     int    // buckets
}

var spans = []span{
	{"24H", "previous 24 hours", true, 24},
	{"7D", "previous 7 days", false, 7},
	{"30D", "previous 30 days", false, 30},
	{"90D", "previous 90 days", false, 90},
}

// window returns the range of s ending now, and the start of each bucket.
func (s span) window(now time.Time) (from, to time.Time, buckets []time.Time) {
	if s.hours {
		from = now.Truncate(time.Hour).Add(-time.Duration(s.n-1) * time.Hour)
		// Truncate works in UTC: put the hour back in local time.
		from = time.Date(from.Year(), from.Month(), from.Day(), from.Hour(), 0, 0, 0, now.Location())
		for i := range s.n {
			buckets = append(buckets, from.Add(time.Duration(i)*time.Hour))
		}
	} else {
		y, m, d := now.Date()
		from = time.Date(y, m, d-(s.n-1), 0, 0, 0, 0, now.Location())
		for i := range s.n {
			buckets = append(buckets, time.Date(y, m, d-(s.n-1)+i, 0, 0, 0, 0, now.Location()))
		}
	}
	return from, now, buckets
}

func (s span) unit() string {
	if s.hours {
		return "hour"
	}
	return "day"
}

// bucketize spreads points the server gave over buckets, which are
// zero where it gave none.
func bucketize(points []point, buckets []time.Time, hours bool) []float64 {
	out := make([]float64, len(buckets))
	if len(buckets) == 0 {
		return out
	}
	loc := buckets[0].Location()
	for _, p := range points {
		t, ok := parseTime(p.X, loc)
		if !ok {
			continue
		}
		if hours {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc)
		} else {
			t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
		}
		if i := slices.IndexFunc(buckets, t.Equal); i >= 0 {
			out[i] += float64(p.Y)
		}
	}
	return out
}

// parseTime reads the times of series: wall clock times in the zone the
// series was asked in, or instants.
func parseTime(s string, loc *time.Location) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000Z07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.In(loc), true
		}
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// localZone is the IANA name of the local time zone, which Umami groups series in.
func localZone() string {
	if tz := browserZone(); tz != "" {
		return tz
	}
	if tz := os.Getenv("TZ"); tz != "" {
		return tz
	}
	if p, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(p, "zoneinfo/"); ok {
			return name
		}
	}
	return "UTC"
}

// figures are a website's numbers over the range the app shows.
type figures struct {
	cur, prev stats
	views     []float64 // per bucket
	visitors  []float64
	loaded    bool
}

// site is a website and what the app knows of it.
type site struct {
	website
	figures
	active int
	err    error

	// What its page shows besides, for the range the app shows and the
	// tag it filters by.
	detailGen int
	detailTag string
	tags      []metric // every tag, whatever the filter
	tagged    figures  // the figures of detailTag, when it is set
	pages     []metric
	referrers []metric
	countries []metric
	detailErr error

	// Who is on it now, as its page shows: the visitors in the last five
	// minutes of each tag, and of each page and country of liveTag.
	liveTag       string
	liveTags      []metric
	livePages     []metric
	liveCountries []metric
}

type page int

const (
	pageSites page = iota
	pageSite
	pageSettings
	pageAdd
	pageManage
	pageAccount
)

// app is the state of the panel. Everything in it is read and changed on
// the main thread: work in other goroutines posts its results back with
// post.
type app struct {
	cfg config
	// sources read each account of cfg, by its ID; newSource makes one for an endpoint and key.
	sources   map[string]source
	newSource func(endpoint, key string) source
	tz        string
	now       func() time.Time
	post      func(func())     // runs a function on the main thread, then redraws
	spawn     func(func())     // starts work in the background
	changed   func(cfg config) // the config changed: save it, update the tray
	onLive    func(n int)      // the count of visitors online changed
	quit      func()

	page     page
	open     string // the ID of the site its page shows
	tag      string // the tag the site's page filters by, or empty for all
	sites    []*site
	listErr  error
	loading  int // loads under way
	gen      int // increments as what is shown changes; results of older ones are dropped
	loadedAt time.Time
	buckets  []time.Time
	selected int // the bucket the pointer is over in the site's chart, or -1
	liveSeq  int // increments with each load of who is on the site's page now

	// The account form's fields, until saved, and the ID of the account it edits, or "" for a new one.
	editAcct     string
	editEndpoint string
	editKey      string
	connecting   bool
	connectErr   string
	// fromLink says the fields were filled in from a umapp://connect link, which the user confirms by connecting.
	fromLink bool

	// The add page's fields, and the ID of the account it adds to.
	addAcct   string
	addName   string
	addDomain string
	adding    bool
	addErr    string
	// The add page's websites of the Cloudflare accounts: loading, what loading them failed with, and the one being added.
	cfSites    []cfSite
	cfLoading  bool
	cfErr      error
	cfTracking string
	cfChosen   string // the website of the Cloudflare accounts Add adds
	// copied is the ID of the website whose tracking code was copied last, while its page shows.
	copied string
	// asking is the alert the panel shows in its own page, while it asks (view.go).
	asking *asked

	// The manage page's website, the page it returns to, and its fields until saved (manage.go).
	managed    website
	manageFrom page
	siteName   string
	siteDomain string
	saving     bool
	saveErr    string
	deleting   bool
	// The manage page's check that the website sends data: whether it ran, and the views of the last day it found.
	checking   bool
	checked    bool
	checkViews float64
	checkErr   string

	// Whether the system starts the app at login, where it can. The
	// system keeps the setting: readLogin asks it, setLogin changes it.
	canLaunchAtLogin bool
	launchAtLogin    bool
	readLogin        func(done func(on bool))
	setLogin         func(on bool)

	// checkUpdates asks the platform's updater for a newer version and
	// shows what it finds; nil where the app does not update itself.
	checkUpdates func()
	// openWindow shows the main window, where the app has one: nil on iOS and the web.
	openWindow func()

	// noTray is set where the panel fills the app, as on iOS, with no
	// menu bar icon to count visitors beside.
	noTray bool

	// sendView counts a page view of path on Umapp's Umami; nil where the
	// app has no switch for it, as on the web. tracked is the page
	// counted last.
	sendView func(path string)
	tracked  page

	// cx is the app's scope, nil until attach; rev counts the changes to
	// the state, which the views follow.
	cx       *core.Scope
	rev      *core.Signal[uint64]
	revision uint64
}

func newApp(cfg config, newSource func(endpoint, key string) source) *app {
	a := &app{
		cfg:       cfg,
		sources:   map[string]source{},
		newSource: newSource,
		tz:        localZone(),
		now:       time.Now,
		post:      func(fn func()) { fn() },
		spawn:     func(fn func()) { fn() },
		changed:   func(config) {},
		onLive:    func(int) {},
		quit:      func() {},
		selected:  -1,

		readLogin: func(done func(bool)) { done(false) },
		setLogin:  func(bool) {},
	}
	a.cfg.migrate()
	for _, ac := range a.cfg.Accounts {
		a.sources[ac.ID] = newSource(ac.Endpoint, ac.Key)
	}
	a.cfg.Range = min(max(a.cfg.Range, 0), len(spans)-1)
	if a.cfg.Sort != sortByViews && a.cfg.Sort != sortByName {
		a.cfg.Sort = sortByVisitors
	}
	a.resetSettings()
	if !a.configured() {
		a.page = pageSettings
	}
	return a
}

// attach makes what shows follow the state, on the app's scope. Later work
// runs in the background and comes back through Post.
func (a *app) attach(cx *core.Scope) {
	a.cx = cx
	a.rev = core.NewSignal(cx, a.revision)
	a.spawn = func(fn func()) { go fn() }
	a.post = func(fn func()) {
		cx.Post(func() {
			fn()
			a.invalidate()
		})
	}
}

// invalidate bumps the revision the views follow after state changed.
func (a *app) invalidate() {
	a.trackPage()
	a.revision++
	if a.rev != nil {
		a.rev.Set(a.revision)
	}
}

func (a *app) commitCfg() {
	a.changed(a.cfg)
	a.invalidate()
}

// setLanguage shows the app in lang, a catalog's language, or the
// system's for "".
func (a *app) setLanguage(lang string) {
	if lang == a.cfg.Language {
		return
	}
	a.cfg.Language = lang
	if a.cx != nil {
		a.cx.SetLocale(lang)
	}
	a.commitCfg()
}

func (a *app) configured() bool { return len(a.cfg.Accounts) > 0 }

// account is the account with id, or nil.
func (a *app) account(id string) *account {
	for i := range a.cfg.Accounts {
		if a.cfg.Accounts[i].ID == id {
			return &a.cfg.Accounts[i]
		}
	}
	return nil
}

// sourceOf is what reads the account with id, or nil.
func (a *app) sourceOf(id string) source { return a.sources[id] }

// dashboardOf is the page of w in Umami's own interface, or "" where its server has none.
func (a *app) dashboardOf(w website) string {
	ac, src := a.account(w.acct), a.sourceOf(w.acct)
	if ac == nil || src == nil || !src.hasDashboard() {
		return ""
	}
	return dashboardURL(ac.Endpoint, w.ID)
}

func (a *app) span() span { return spans[a.cfg.Range] }

func (a *app) site(id string) *site {
	for _, s := range a.sites {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// ordered returns every site in the order the app shows them: by name, or
// those with the most visitors or views first.
func (a *app) ordered() []*site {
	out := slices.Clone(a.sites)
	byName := func(x, y *site) int {
		return strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
	}
	key := func(s *site) num { return s.cur.Visitors }
	if a.cfg.Sort == sortByViews {
		key = func(s *site) num { return s.cur.Pageviews }
	}
	slices.SortStableFunc(out, func(x, y *site) int {
		if a.cfg.Sort != sortByName {
			if c := cmp.Compare(key(y), key(x)); c != 0 {
				return c
			}
		}
		return byName(x, y)
	})
	return out
}

// setSort shows the sites by visitors, views or name.
func (a *app) setSort(sort int) {
	if sort == a.cfg.Sort || sort != sortByVisitors && sort != sortByViews && sort != sortByName {
		return
	}
	a.cfg.Sort = sort
	a.commitCfg()
}

// totals sums the sites shown.
func (a *app) totals() (cur, prev stats, visitors []float64, active int, loaded bool) {
	loaded = true
	for _, s := range a.ordered() {
		if !s.loaded {
			loaded = false
		}
		cur.Pageviews += s.cur.Pageviews
		cur.Visitors += s.cur.Visitors
		cur.Visits += s.cur.Visits
		prev.Pageviews += s.prev.Pageviews
		prev.Visitors += s.prev.Visitors
		prev.Visits += s.prev.Visits
		active += s.active
		if visitors == nil {
			visitors = make([]float64, len(s.visitors))
		}
		for i := range min(len(visitors), len(s.visitors)) {
			visitors[i] += s.visitors[i]
		}
	}
	return cur, prev, visitors, active, loaded
}

// liveTotal is the count of visitors on the sites shown now.
func (a *app) liveTotal() int {
	n := 0
	for _, s := range a.ordered() {
		n += s.active
	}
	return n
}

// refresh loads the list of websites of every account, then each one's numbers for the range
// shown.
func (a *app) refresh() {
	if !a.configured() {
		return
	}
	a.gen++
	gen := a.gen
	type reader struct {
		id  string
		src source
	}
	var readers []reader
	for _, ac := range a.cfg.Accounts {
		if src := a.sourceOf(ac.ID); src != nil {
			readers = append(readers, reader{ac.ID, src})
		}
	}
	sp := a.span()
	from, to, buckets := sp.window(a.now())
	a.buckets = buckets
	a.listErr = nil
	a.loading++
	a.invalidate()
	a.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		// Every account's list first, merged at once, then each website's numbers.
		lists := make([][]website, len(readers))
		errs := make([]error, len(readers))
		var wg sync.WaitGroup
		for i, r := range readers {
			wg.Add(1)
			go func() { defer wg.Done(); lists[i], errs[i] = r.src.websites(ctx) }()
		}
		wg.Wait()
		a.post(func() {
			if gen != a.gen {
				return
			}
			for i, r := range readers {
				if errs[i] != nil {
					// The account's websites stay as they were.
					if a.listErr == nil {
						a.listErr = errs[i]
					}
					continue
				}
				a.merge(r.id, lists[i])
			}
		})
		limit := make(chan struct{}, 6)
		for i, r := range readers {
			for _, w := range lists[i] {
				wg.Add(1)
				go func() {
					defer wg.Done()
					limit <- struct{}{}
					defer func() { <-limit }()
					a.loadSite(ctx, r.src, gen, w.ID, sp, from, to, buckets)
				}()
			}
		}
		wg.Wait()
		a.post(func() {
			a.loading--
			if gen == a.gen {
				a.loadedAt = a.now()
			}
		})
	})
	if a.page == pageSite {
		a.loadDetail()
		a.loadLive()
	}
}

// merge keeps the sites the server of account acct listed, and what is known of them, beside the other accounts' sites. A website another account lists already shows once.
func (a *app) merge(acct string, list []website) {
	sites := slices.DeleteFunc(slices.Clone(a.sites), func(s *site) bool { return s.acct == acct })
	for _, w := range list {
		s := a.site(w.ID)
		if s != nil && s.acct != acct {
			continue
		}
		if s == nil {
			s = &site{}
		}
		w.acct = acct
		s.website = w
		sites = append(sites, s)
	}
	a.sites = sites
	if a.page == pageSite && a.site(a.open) == nil {
		a.page = pageSites
	}
}

func (a *app) loadSite(ctx context.Context, src source, gen int, id string, sp span, from, to time.Time, buckets []time.Time) {
	var (
		cur, prev       stats
		views, visitors []point
		active          int
		errs            [3]error
		wg              sync.WaitGroup
	)
	wg.Add(3)
	go func() { defer wg.Done(); cur, prev, errs[0] = src.stats(ctx, id, from, to, "") }()
	go func() {
		defer wg.Done()
		views, visitors, errs[1] = src.series(ctx, id, from, to, sp.unit(), a.tz, "")
	}()
	go func() { defer wg.Done(); active, errs[2] = src.active(ctx, id) }()
	wg.Wait()
	a.post(func() {
		s := a.site(id)
		if gen != a.gen || s == nil {
			return
		}
		s.err = nil
		for _, err := range errs {
			if err != nil {
				s.err = err
				break
			}
		}
		if errs[0] == nil {
			s.cur, s.prev = cur, prev
		}
		if errs[1] == nil {
			s.views = bucketize(views, buckets, sp.hours)
			s.visitors = bucketize(visitors, buckets, sp.hours)
		}
		if errs[2] == nil {
			s.active = active
		}
		s.loaded = true
		a.onLive(a.liveTotal())
	})
}

// refreshActive updates how many people are on each site now, as the menu
// bar shows.
func (a *app) refreshActive() {
	if !a.configured() || len(a.sites) == 0 {
		return
	}
	ids := make([]string, len(a.sites))
	srcs := make([]source, len(a.sites))
	for i, s := range a.sites {
		ids[i], srcs[i] = s.ID, a.sourceOf(s.acct)
	}
	a.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		counts := make([]int, len(ids))
		errs := make([]error, len(ids))
		var wg sync.WaitGroup
		for i, id := range ids {
			if srcs[i] == nil {
				errs[i] = errNoAccount
				continue
			}
			wg.Add(1)
			go func() { defer wg.Done(); counts[i], errs[i] = srcs[i].active(ctx, id) }()
		}
		wg.Wait()
		a.post(func() {
			for i, id := range ids {
				if s := a.site(id); s != nil && errs[i] == nil {
					s.active = counts[i]
				}
			}
			a.onLive(a.liveTotal())
		})
	})
	if a.page == pageSite {
		a.loadLive()
	}
}

// liveWindow is how far back Umami counts visitors online.
const liveWindow = 5 * time.Minute

// loadLive loads who is on the open site now, over the window Umami counts
// visitors online in: each tag's, and the pages and countries of the tag
// the page filters by.
func (a *app) loadLive() {
	s := a.site(a.open)
	if s == nil || a.sourceOf(s.acct) == nil {
		return
	}
	a.liveSeq++
	seq, id, tag, src := a.liveSeq, s.ID, a.tag, a.sourceOf(s.acct)
	to := a.now()
	from := to.Add(-liveWindow)
	a.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var (
			tags, pages, countries []metric
			errs                   [2]error
			wg                     sync.WaitGroup
		)
		wg.Add(3)
		// Servers without tags refuse to list them: show none.
		go func() { defer wg.Done(); tags, _ = src.metrics(ctx, id, "tag", from, to, 50, "") }()
		go func() { defer wg.Done(); pages, errs[0] = src.metrics(ctx, id, "path", from, to, 20, tag) }()
		go func() { defer wg.Done(); countries, errs[1] = src.metrics(ctx, id, "country", from, to, 20, tag) }()
		wg.Wait()
		a.post(func() {
			s := a.site(id)
			if s == nil || seq != a.liveSeq || errs[0] != nil || errs[1] != nil {
				return
			}
			s.liveTag, s.liveTags, s.livePages, s.liveCountries = tag, tags, pages, countries
		})
	})
}

// online is how many visitors are on x now, of a breakdown in the last
// five minutes.
func online(live []metric, x string) int {
	for _, m := range live {
		if m.X == x {
			return int(m.Y)
		}
	}
	return 0
}

// withOnline adds to the top values of a breakdown those that visitors
// are on now beyond them, whose count over the range is unknown (-1).
func withOnline(rows, live []metric) []metric {
	out := slices.Clone(rows)
	for _, m := range live {
		if m.Y > 0 && !slices.ContainsFunc(rows, func(r metric) bool { return r.X == m.X }) {
			out = append(out, metric{X: m.X, Y: -1})
		}
	}
	return out
}

// openSite shows a site's page.
func (a *app) openSite(id string) {
	a.page, a.open, a.tag, a.selected, a.copied = pageSite, id, "", -1, ""
	a.invalidate()
	a.loadDetail()
	a.loadLive()
}

// setTag shows the site's page for the events of a tag, or for all of them
// when it is empty.
func (a *app) setTag(tag string) {
	if tag == a.tag {
		return
	}
	a.tag, a.selected = tag, -1
	a.invalidate()
	a.loadDetail()
	a.loadLive()
}

// shown is what the site's page shows: the site's figures, or the tag's.
func (a *app) shown(s *site) figures {
	if a.tag == "" {
		return s.figures
	}
	if s.detailTag != a.tag {
		return figures{}
	}
	return s.tagged
}

func (a *app) back() {
	if a.page == pageAccount {
		a.resetSettings()
		a.page = pageSettings
		a.invalidate()
		return
	}
	if a.page == pageSettings {
		a.resetSettings()
	}
	if a.page == pageManage && (a.manageFrom == pageSettings || a.manageFrom == pageAccount && a.account(a.editAcct) != nil ||
		a.manageFrom == pageSite && a.site(a.open) != nil) {
		a.page, a.copied = a.manageFrom, ""
		a.invalidate()
		return
	}
	a.page, a.selected, a.copied = pageSites, -1, ""
	a.invalidate()
}

// startAdd shows the page that adds a website, to the account of the website open.
func (a *app) startAdd() {
	acct := ""
	if s := a.site(a.open); s != nil && a.page == pageSite {
		acct = s.acct
	}
	a.startAddTo(acct)
}

// startAddTo shows the page that adds a website to the account with id, or to the first.
func (a *app) startAddTo(id string) {
	a.addAcct = id
	if a.account(a.addAcct) == nil && a.configured() {
		a.addAcct = a.cfg.Accounts[0].ID
	}
	a.addName, a.addDomain, a.addErr, a.copied = "", "", "", ""
	a.cfSites, a.cfErr, a.cfTracking, a.cfChosen = nil, nil, "", ""
	a.page = pageAdd
	a.invalidate()
	a.loadCloudflareSites()
}

// loadCloudflareSites loads the websites of the Cloudflare accounts the add page offers, from Umapp's own server only.
func (a *app) loadCloudflareSites() {
	acct, src := a.addAcct, a.sourceOf(a.addAcct)
	if src == nil || src.hasDashboard() || a.cfLoading {
		return
	}
	a.cfLoading = true
	a.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		sites, err := src.cloudflareSites(ctx)
		a.post(func() {
			a.cfLoading = false
			if acct != a.addAcct {
				a.loadCloudflareSites()
				return
			}
			a.cfSites, a.cfErr = sites, err
		})
	})
}

// setAddAccount makes the add page add to the account with id, and offers that account's Cloudflare websites.
func (a *app) setAddAccount(id string) {
	if id == a.addAcct || a.account(id) == nil {
		return
	}
	a.addAcct, a.addErr = id, ""
	a.cfSites, a.cfErr, a.cfChosen = nil, nil, ""
	a.invalidate()
	a.loadCloudflareSites()
}

// trackSite adds the Cloudflare accounts' website of domain, then shows its page and loads the list again.
func (a *app) trackSite(domain string) {
	acct, src := a.addAcct, a.sourceOf(a.addAcct)
	if a.cfTracking != "" || a.adding || src == nil {
		return
	}
	a.cfTracking, a.addErr = domain, ""
	a.invalidate()
	a.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		w, err := src.trackSite(ctx, domain)
		a.post(func() {
			a.cfTracking = ""
			if err != nil {
				a.addErr = err.Error()
				return
			}
			w.acct = acct
			a.openManage(w, pageSites)
			a.refresh()
		})
	})
}

// addWebsite adds the add page's website to the account, then shows its page, with the tracking code to embed, and loads the list again.
func (a *app) addWebsite() {
	domain := bareDomain(a.addDomain)
	acct, src := a.addAcct, a.sourceOf(a.addAcct)
	if a.adding || domain == "" || src == nil {
		return
	}
	name := strings.TrimSpace(a.addName)
	if name == "" {
		name = domain
	}
	a.adding, a.addErr = true, ""
	a.invalidate()
	a.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		w, err := src.addWebsite(ctx, name, domain)
		a.post(func() {
			a.adding = false
			if err != nil {
				a.addErr = err.Error()
				return
			}
			w.acct = acct
			a.openManage(w, pageSites)
			a.refresh()
		})
	})
}

// bareDomain is the host of what the user typed, an address or a domain, or "" when it names none.
func bareDomain(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// loadDetail loads the tags and the breakdowns the site's page shows, once
// per range and tag, and the tag's figures when it filters by one.
func (a *app) loadDetail() {
	s := a.site(a.open)
	if s == nil || a.sourceOf(s.acct) == nil || s.detailGen == a.gen && s.detailTag == a.tag {
		return
	}
	s.detailGen, s.detailTag, s.detailErr = a.gen, a.tag, nil
	s.pages, s.referrers, s.countries = nil, nil, nil
	s.tagged = figures{}
	gen, tag, id, src := a.gen, a.tag, s.ID, a.sourceOf(s.acct)
	sp := a.span()
	from, to, buckets := sp.window(a.now())
	a.loading++
	a.invalidate()
	a.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var (
			res             [3][]metric
			errs            [5]error
			tags            []metric
			cur, prev       stats
			views, visitors []point
			wg              sync.WaitGroup
		)
		for i, kind := range []string{"path", "referrer", "country"} {
			wg.Add(1)
			go func() { defer wg.Done(); res[i], errs[i] = src.metrics(ctx, id, kind, from, to, 6, tag) }()
		}
		// Servers without tags refuse to list them: show no filter.
		wg.Add(1)
		go func() { defer wg.Done(); tags, _ = src.metrics(ctx, id, "tag", from, to, 50, "") }()
		if tag != "" {
			wg.Add(2)
			go func() { defer wg.Done(); cur, prev, errs[3] = src.stats(ctx, id, from, to, tag) }()
			go func() {
				defer wg.Done()
				views, visitors, errs[4] = src.series(ctx, id, from, to, sp.unit(), a.tz, tag)
			}()
		}
		wg.Wait()
		a.post(func() {
			a.loading--
			s := a.site(id)
			if s == nil || s.detailGen != gen || s.detailTag != tag {
				return
			}
			s.tags = slices.DeleteFunc(tags, func(m metric) bool { return m.X == "" })
			s.pages, s.referrers, s.countries = res[0], res[1], res[2]
			if tag != "" {
				s.tagged = figures{cur: cur, prev: prev, loaded: true,
					views: bucketize(views, buckets, sp.hours), visitors: bucketize(visitors, buckets, sp.hours)}
			}
			for _, err := range errs {
				if err != nil {
					s.detailErr = err
					break
				}
			}
		})
	})
}

// setRange shows another range of time.
func (a *app) setRange(i int) {
	if i == a.cfg.Range || i < 0 || i >= len(spans) {
		return
	}
	a.cfg.Range = i
	a.selected = -1
	for _, s := range a.sites {
		s.loaded = false
	}
	a.commitCfg()
	a.refresh()
}

// stale reports whether the numbers shown are old enough to load again as
// the panel opens.
func (a *app) stale() bool {
	return a.loadedAt.IsZero() || a.now().Sub(a.loadedAt) > time.Minute
}

// resetSettings empties the account form, which adds an account.
func (a *app) resetSettings() {
	a.editAccount("")
	if a.canLaunchAtLogin {
		a.readLogin(func(on bool) {
			a.launchAtLogin = on
			a.invalidate()
		})
	}
}

// editAccount fills the account form in with the account with id, or with nothing for a new one.
func (a *app) editAccount(id string) {
	a.fromLink, a.connectErr = false, ""
	a.editAcct, a.editEndpoint, a.editKey = "", cloudEndpoint, ""
	if ac := a.account(id); ac != nil {
		a.editAcct, a.editEndpoint, a.editKey = ac.ID, ac.Endpoint, ac.Key
	}
}

// openAccount shows the account page of the account with id, or of a new one for "".
func (a *app) openAccount(id string) {
	a.editAccount(id)
	a.page = pageAccount
	a.invalidate()
}

func (a *app) setLaunchAtLogin(on bool) {
	if on == a.launchAtLogin {
		return
	}
	a.setLogin(on)
	a.launchAtLogin = on
	a.invalidate()
}

// connect tries the account form's endpoint and key, and keeps them if Umami
// takes them: as the account the form edits, or as a new one.
func (a *app) connect() {
	endpoint := normalizeEndpoint(a.editEndpoint)
	key := strings.TrimSpace(a.editKey)
	if key == "" {
		a.connectErr = "Paste an API key."
		a.invalidate()
		return
	}
	a.editEndpoint = endpoint
	a.connecting, a.connectErr = true, ""
	a.invalidate()
	editing := a.editAcct
	src := a.newSource(endpoint, key)
	a.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := src.websites(ctx)
		a.post(func() {
			a.connecting = false
			if err != nil {
				a.connectErr = err.Error()
				return
			}
			first := !a.configured()
			a.fromLink = false
			// The same key on the same server is an account the app has already.
			if editing == "" && slices.ContainsFunc(a.cfg.Accounts, func(ac account) bool { return ac.Endpoint == endpoint && ac.Key == key }) {
				a.finishConnect(first)
				return
			}
			ac := a.account(editing)
			if ac == nil {
				a.cfg.Accounts = append(a.cfg.Accounts, account{ID: newAccountID()})
				ac = &a.cfg.Accounts[len(a.cfg.Accounts)-1]
			}
			ac.Endpoint, ac.Key = endpoint, key
			a.sources[ac.ID] = src
			a.dropSites(ac.ID)
			a.commitCfg()
			a.finishConnect(first)
		})
	})
}

// finishConnect leaves the account form once connected: for the list the first time, else for the settings.
func (a *app) finishConnect(first bool) {
	a.editAccount("")
	switch {
	case first:
		a.page = pageSites
	case a.page == pageAccount:
		a.page = pageSettings
	}
	a.invalidate()
	a.refresh()
}

// dropSites forgets the sites of the account with id.
func (a *app) dropSites(id string) {
	a.sites = slices.DeleteFunc(a.sites, func(s *site) bool { return s.acct == id })
	if a.site(a.open) == nil {
		a.open = ""
		if a.page == pageSite {
			a.page = pageSites
		}
	}
}

// disconnect forgets the account with id and its websites, showing the settings to connect again once none is left.
func (a *app) disconnect(id string) {
	a.cfg.Accounts = slices.DeleteFunc(a.cfg.Accounts, func(ac account) bool { return ac.ID == id })
	delete(a.sources, id)
	a.dropSites(id)
	a.listErr = nil
	a.gen++
	a.editAccount("")
	a.page = pageSettings
	a.commitCfg()
	a.refresh()
}

// change is how much cur grew from prev, as a fraction, and whether there
// was anything before to compare with.
func change(cur, prev float64) (float64, bool) {
	if prev == 0 || math.IsNaN(prev) {
		return 0, false
	}
	return (cur - prev) / prev, true
}

// openLink fills in the settings from a link umapp://connect?endpoint=…&key=…, as bun run deploy opens, and shows them for the user to connect; it reports whether link was one. Anyone can make such a link, so it connects nothing by itself.
func (a *app) openLink(link string) bool {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "umapp" || u.Host != "connect" {
		return false
	}
	q := u.Query()
	endpoint, key := strings.TrimSpace(q.Get("endpoint")), strings.TrimSpace(q.Get("key"))
	e, err := url.Parse(endpoint)
	if err != nil || (e.Scheme != "https" && e.Scheme != "http") || e.Host == "" || key == "" {
		return false
	}
	// A link to a server the app reads already gives that account a new key.
	id := ""
	for _, ac := range a.cfg.Accounts {
		if ac.Endpoint == normalizeEndpoint(endpoint) {
			id = ac.ID
			break
		}
	}
	a.editAccount(id)
	a.editEndpoint, a.editKey, a.fromLink = endpoint, key, true
	a.page = pageSettings
	if a.configured() {
		a.page = pageAccount
	}
	a.invalidate()
	return true
}
