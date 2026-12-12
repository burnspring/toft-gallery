package main

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// A target address is something somebody typed, so it is server-side input and
// gets the treatment that deserves: https only, no credentials in the URL, and
// no private, loopback or link-local resolved address.
//
// With one deliberate exception. An on-premises estate's other installs are
// frequently on RFC1918, so a blanket refusal would make the feature unusable
// in exactly the environment it is for. The console therefore takes an
// operator-set allow-list of private ranges rather than pretending the rule can
// be absolute.
//
// This is the console's own decision and is stated as such. It is **not** the
// platform's `safefetch` and must not be described as it.
// ownOrigin is the origin of the address the platform gave this app for itself
// (TOFT_API_URL), or "" when it gave none.
func ownOrigin(apiURL string) string {
	u, err := url.Parse(strings.TrimSpace(apiURL))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// ownAddress is validateTargetURL with one exception: the address the platform
// itself gave this app. That address is nearly always loopback or a
// cluster-internal name — exactly what the rule refuses — and it is not
// something a person typed but what Toft says it is, so making an administrator
// allow-list 127.0.0.0/8 to add the install the console is running on would be
// a step that protects nothing.
//
// The source row needs it, and so may a target: pointing a target at this same
// install is how the console is tried out before a second install exists. The
// two rows still hold different keys — read-scoped for the source, deploy-scoped
// for the target — and a migration to the same install lands under another name
// (sameInstallSlug), because the source app already holds its own.
func ownAddress(raw, apiURL string, allowedRanges []string) (string, error) {
	if own := ownOrigin(apiURL); own != "" && ownOrigin(raw) == own {
		if u, _ := url.Parse(strings.TrimSpace(raw)); u != nil && (u.Path == "" || u.Path == "/") && u.User == nil {
			return own, nil
		}
	}
	return validateTargetURL(raw, allowedRanges)
}

// targetAddress is the address a saved row gets. The source and a target on
// this install ("self") take the address Toft gave this app, whatever the form
// carried — the console knows it, so it does not ask; another install's is the
// one typed, held to validateTargetURL.
func targetAddress(choice, raw, apiURL string, allowedRanges []string) (string, error) {
	if choice == TargetKindSource || choice == "self" {
		if own := ownOrigin(apiURL); own != "" {
			return own, nil
		}
		if strings.TrimSpace(raw) == "" {
			return "", fmt.Errorf("Toft didn’t give this app its own address; choose “Another install” and enter this install’s address")
		}
	}
	return ownAddress(raw, apiURL, allowedRanges)
}

// sameInstall reports whether a target is the install the source row names.
func sameInstall(target, source *Target) bool {
	return target != nil && source != nil &&
		strings.TrimRight(target.BaseURL, "/") == strings.TrimRight(source.BaseURL, "/")
}

// sameInstallSlug is the default name for an app's first migration to a target
// that is this same install: the source slug would collide with the source app,
// so the target's label is appended — orders on a target labelled "Test" lands
// as orders-test. The base is cut, not the suffix, so the name still says where
// it went.
func sameInstallSlug(appSlug, targetLabel string) string {
	base, suffix := sanitizeSlug(appSlug), sanitizeSlug(targetLabel)
	if suffix == "" {
		suffix = "copy"
	}
	if room := maxSlugLen - len(suffix) - 1; len(base) > room {
		base = strings.Trim(base[:max(room, 0)], "-")
	}
	if base == "" {
		return suffix
	}
	return base + "-" + suffix
}

func validateTargetURL(raw string, allowedRanges []string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("an address is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("that isn’t a valid URL: %v", err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", fmt.Errorf("the address must start with https:// (http:// is accepted only inside an allowed private range)")
	}
	if u.User != nil {
		return "", fmt.Errorf("remove the credentials from the URL and put the key in the Deploy key field")
	}
	if u.Host == "" {
		return "", fmt.Errorf("the address has no host")
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("enter the install’s address only, with no path")
	}

	host := u.Hostname()
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return "", fmt.Errorf("%s doesn’t resolve from this install", host)
	}
	nets := parseCIDRs(allowedRanges)
	for _, ip := range ips {
		if !isPrivate(ip) {
			continue
		}
		if !inAny(ip, nets) {
			return "", fmt.Errorf("%s resolves to %s, a private address that isn’t allowed; add its range in Settings, or use a public name",
				host, ip)
		}
		// A private address that *is* allowed may be plain http: an estate on
		// RFC1918 frequently terminates TLS somewhere else, and refusing it
		// would be a rule that only ever refuses the intended case.
		return strings.TrimRight(u.Scheme+"://"+u.Host, "/"), nil
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("a public address must be https")
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host, "/"), nil
}

func parseCIDRs(ranges []string) []*net.IPNet {
	var out []*net.IPNet
	for _, r := range ranges {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if _, n, err := net.ParseCIDR(r); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func inAny(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func isPrivate(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}
