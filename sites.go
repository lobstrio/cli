package main

import (
	"net/url"
	"sort"
	"strings"
)

// Site is a site an account connects to (`site` of POST /v2/accounts), and what its session is made of in a
// browser: the hosts whose cookies the browser sends it, and the cookies that say someone is signed in.
type Site struct {
	ID      string
	Title   string
	Aliases []string
	Targets []Target
	// Track: its accounts connect with the device part of LinkedIn's `x-li-track` too (the time zone and screen its
	// page reads on the machine); lobstr.io reads the app's version on LinkedIn's own page.
	Track bool
}

// Target is one place a site's account lives. Every site has one, but Amazon: one per country store, each with
// its own session cookies and its own account.
type Target struct {
	Label string   // amazon.fr; the site's own domain for the others
	Hosts []string // the hosts whose cookies make the session, as the browser sends them
	Login []string // every one of these cookies is there when someone is signed in
	// Member is, for a site that gives its login cookies to visitors too, the value a cookie has for a member only.
	Member map[string]string
	SignIn string // where to sign in
}

// The suffix of amazon's session cookies by store: `main` for amazon.com, `acbuk` for amazon.co.uk, `acb` and the
// country for the others (at-acbfr).
var amazonStores = []struct{ country, host string }{
	{"US", "www.amazon.com"}, {"CA", "www.amazon.ca"}, {"MX", "www.amazon.com.mx"}, {"BR", "www.amazon.com.br"},
	{"GB", "www.amazon.co.uk"}, {"IE", "www.amazon.ie"}, {"DE", "www.amazon.de"}, {"FR", "www.amazon.fr"},
	{"IT", "www.amazon.it"}, {"ES", "www.amazon.es"}, {"NL", "www.amazon.nl"}, {"BE", "www.amazon.com.be"},
	{"SE", "www.amazon.se"}, {"PL", "www.amazon.pl"}, {"TR", "www.amazon.com.tr"}, {"AE", "www.amazon.ae"},
	{"SA", "www.amazon.sa"}, {"EG", "www.amazon.eg"}, {"IN", "www.amazon.in"}, {"JP", "www.amazon.co.jp"},
	{"SG", "www.amazon.sg"}, {"AU", "www.amazon.com.au"}, {"ZA", "www.amazon.co.za"},
}

func amazonSuffix(country string) string {
	switch country {
	case "US":
		return "main"
	case "GB":
		return "acbuk"
	}
	return "acb" + strings.ToLower(country)
}

func amazonTargets() []Target {
	targets := make([]Target, 0, len(amazonStores))
	for _, store := range amazonStores {
		targets = append(targets, Target{
			Label:  strings.TrimPrefix(store.host, "www."),
			Hosts:  []string{store.host},
			Login:  []string{"session-id", "at-" + amazonSuffix(store.country)},
			SignIn: "https://" + store.host + "/",
		})
	}
	return targets
}

// sites lists the sites the API v2 connects accounts to.
func sites() []Site {
	return []Site{
		{ID: "amazon", Title: "Amazon", Targets: amazonTargets()},
		{ID: "facebook", Title: "Facebook", Aliases: []string{"fb", "facebook_marketplace", "marketplace"},
			Targets: []Target{{Label: "facebook.com", Hosts: []string{"www.facebook.com"}, Login: []string{"c_user", "xs"}, SignIn: "https://www.facebook.com/login/"}}},
		{ID: "instagram", Title: "Instagram", Aliases: []string{"ig", "insta"},
			// A visitor has `csrftoken` and `ig_did` too: `sessionid` is the login. `ig_did`, the browser's id, goes
			// with it: the page sends it with each call (captures of 25/12/2026, signed in).
			Targets: []Target{{Label: "instagram.com", Hosts: []string{"www.instagram.com"}, Login: []string{"sessionid", "csrftoken", "ig_did"},
				SignIn: "https://www.instagram.com/accounts/login/"}}},
		{ID: "leboncoin", Title: "Leboncoin", Aliases: []string{"lbc"},
			Targets: []Target{{Label: "leboncoin.fr", Hosts: []string{"www.leboncoin.fr", "auth.leboncoin.fr"}, Login: []string{"__Secure-Login"}, SignIn: "https://www.leboncoin.fr/"}}},
		{ID: "linkedin", Title: "LinkedIn", Track: true,
			Targets: []Target{{Label: "linkedin.com", Hosts: []string{"www.linkedin.com"}, Login: []string{"li_at", "JSESSIONID"}, SignIn: "https://www.linkedin.com/"}}},
		{ID: "pinterest", Title: "Pinterest",
			// A visitor has `_pinterest_sess` and `csrftoken` too: `_auth` says 1 for a member, 0 for a visitor
			// (captures of 30/11 to 16/12/2026, signed in and signed out).
			Targets: []Target{{Label: "pinterest.com", Hosts: []string{"www.pinterest.com"}, Login: []string{"_pinterest_sess", "csrftoken", "_auth"},
				Member: map[string]string{"_auth": "1"}, SignIn: "https://www.pinterest.com/login/"}}},
		{ID: "sales_navigator", Title: "Sales Navigator", Aliases: []string{"sales-navigator", "salesnavigator", "salesnav", "sales_nav", "sales-nav"}, Track: true,
			Targets: []Target{{Label: "linkedin.com/sales", Hosts: []string{"www.linkedin.com"}, Login: []string{"li_at", "JSESSIONID", "li_a"}, SignIn: "https://www.linkedin.com/sales/"}}},
		{ID: "x", Title: "X", Aliases: []string{"twitter"},
			Targets: []Target{{Label: "x.com", Hosts: []string{"x.com"}, Login: []string{"auth_token", "ct0"}, SignIn: "https://x.com/login"}}},
	}
}

func siteNames() string {
	names := []string{}
	for _, s := range sites() {
		names = append(names, s.ID)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// resolveSite reads what a person typed for a site: its id (amazon), another name of it (twitter), or its
// address (amazon.fr, https://www.amazon.fr/dp/...). The second value is the one target named, when the name
// says which (amazon.fr); empty when every target of the site is a candidate (amazon).
func resolveSite(typed string) (Site, string, bool) {
	name := strings.ToLower(strings.TrimSpace(typed))
	host := name
	if strings.Contains(name, "/") || strings.Contains(name, ".") {
		raw := name
		if !strings.Contains(raw, "//") {
			raw = "https://" + raw
		}
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			host = u.Hostname()
			if strings.HasSuffix(host, "linkedin.com") && strings.HasPrefix(u.Path, "/sales") {
				name = "sales_navigator"
			}
		}
	}
	host = strings.TrimPrefix(host, "www.")
	if host == "twitter.com" {
		host = "x.com"
	}
	for _, site := range sites() {
		if name == site.ID {
			return site, "", true
		}
		for _, alias := range site.Aliases {
			if name == alias {
				return site, "", true
			}
		}
	}
	for _, site := range sites() {
		for _, target := range site.Targets {
			for _, h := range target.Hosts {
				if host == strings.TrimPrefix(h, "www.") || host == h {
					if len(site.Targets) > 1 {
						return site, target.Label, true
					}
					return site, "", true
				}
			}
		}
	}
	return Site{}, "", false
}

// hostKeys lists how a browser stores the cookies it sends a host: the host's own (host-only cookies), and every
// domain it belongs to, with the leading dot Chrome writes (.www.amazon.fr, .amazon.fr).
func hostKeys(host string) []string {
	keys := []string{host}
	labels := strings.Split(host, ".")
	for i := 0; i+1 < len(labels); i++ {
		keys = append(keys, "."+strings.Join(labels[i:], "."))
	}
	return keys
}

// byValue says whether some of the site's sign-ins are told by a cookie's value, not its name alone.
func (s Site) byValue() bool {
	for _, t := range s.Targets {
		if len(t.Member) > 0 {
			return true
		}
	}
	return false
}
