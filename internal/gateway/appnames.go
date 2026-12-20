package gateway

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/DIYgod/pinky/internal/driver"
)

// Finding an app by the name an agent gives. Only a sure match is taken: the
// id, the app's name or one of its aliases (an iPhone app's bundle name when
// its home screen shows another, driver.App.Aliases), or a well-known name
// below. A name that is only part
// of an app's name is not: "微信" is part of "微信读书" (WeRead), while WeChat's
// bundle is named WeChat on an iPhone in any language (GitHub issue #7). Such
// apps are offered to the agent to choose from instead.

// appMatch is what a name finds among the installed apps.
type appMatch struct {
	app driver.App
	ok  bool
	// similar are apps the name may mean: names that hold it, or several
	// apps of that name. The agent names the one it means.
	similar []driver.App
}

// knownApps are names people use for well-known apps whose installed name
// may differ, such as an iPhone app's English bundle name (WeChat for 微信),
// by the ids of their iOS and Android builds. A name finds the app only
// when one of these ids is installed.
var knownApps = map[string][]string{
	"微信":     {"com.tencent.xin", "com.tencent.mm"},
	"wechat": {"com.tencent.xin", "com.tencent.mm"},
	"企业微信":   {"com.tencent.ww", "com.tencent.wework"},
	"wecom":  {"com.tencent.ww", "com.tencent.wework"},
	"微信读书":   {"com.tencent.weread"},
	"weread": {"com.tencent.weread"},
	"支付宝":    {"com.alipay.iphoneclient", "com.eg.android.AlipayGphone"},
	"alipay": {"com.alipay.iphoneclient", "com.eg.android.AlipayGphone"},
	"淘宝":     {"com.taobao.taobao4iphone", "com.taobao.taobao"},
	"taobao": {"com.taobao.taobao4iphone", "com.taobao.taobao"},
	"抖音":     {"com.ss.iphone.ugc.Aweme", "com.ss.android.ugc.aweme"},
	"douyin": {"com.ss.iphone.ugc.Aweme", "com.ss.android.ugc.aweme"},
	"微博":     {"com.sina.weibo"},
	"weibo":  {"com.sina.weibo"},
	"网易云音乐":  {"com.netease.cloudmusic"},

	// The English names of iPhone system apps whose bundle ids do not hold
	// them, so idMatches cannot find them on a phone in another language
	// ("Settings" is "Ajustes" in Portuguese, GitHub issue #148).
	"settings":         {"com.apple.Preferences"},
	"photos":           {"com.apple.mobileslideshow"},
	"messages":         {"com.apple.MobileSMS"},
	"phone":            {"com.apple.mobilephone"},
	"contacts":         {"com.apple.MobileAddressBook"},
	"calendar":         {"com.apple.mobilecal"},
	"clock":            {"com.apple.mobiletimer"},
	"files":            {"com.apple.DocumentsApp"},
	"wallet":           {"com.apple.Passbook"},
	"tv":               {"com.apple.tv"},
	"apple tv":         {"com.apple.tv"},
	"watch":            {"com.apple.Bridge"},
	"itunes store":     {"com.apple.MobileStore"},
	"apple store":      {"com.apple.store.Jolly"},
	"image playground": {"com.apple.GenerativePlaygroundApp"},
}

// appsNow returns the apps on a phone as its driver has them at once
// (driver.AppsNower): an iPhone's list as it was read last, where Apps would
// first read it again once it is 30 s old, seconds over Wi-Fi (GitHub issue
// #276). now says the list came from AppsNow; other phones' come from Apps.
func appsNow(ctx context.Context, dev driver.Device) (apps []driver.App, now bool, err error) {
	if dev == nil {
		return nil, false, driver.ErrOffline
	}
	if an, ok := dev.(driver.AppsNower); ok {
		apps, err = an.AppsNow(ctx)
		return apps, true, err
	}
	apps, err = dev.Apps(ctx)
	return apps, false, err
}

// findAppNow finds an app by the name an agent gives (findApp) in the list
// the driver has at once (appsNow). A name that list has no sure match for,
// which may be an app installed since it was read, is looked up once more
// in the list Apps returns, read again when it is old.
func findAppNow(ctx context.Context, dev driver.Device, name string) (appMatch, error) {
	ms, err := findAppsNow(ctx, dev, []string{name})
	if err != nil {
		return appMatch{}, err
	}
	return ms[0], nil
}

// findAppsNow is findAppNow for several names, with one list for them all
// and at most one more look in Apps, for every name the first list has no
// sure match for. When that look fails, ms still holds the first list's
// matches and err says why: whether the names without a sure match name
// apps installed since cannot be told. When the first list fails, ms is
// nil.
func findAppsNow(ctx context.Context, dev driver.Device, names []string) (ms []appMatch, err error) {
	apps, now, err := appsNow(ctx, dev)
	if err != nil {
		return nil, err
	}
	ms = make([]appMatch, len(names))
	again := false
	for i, name := range names {
		ms[i] = findApp(apps, name)
		again = again || (!ms[i].ok && now)
	}
	if !again {
		return ms, nil
	}
	if apps, err = dev.Apps(ctx); err != nil {
		return ms, err
	}
	for i, name := range names {
		if !ms[i].ok {
			ms[i] = findApp(apps, name)
		}
	}
	return ms, nil
}

// matchApp finds an app by a sure match (see findApp).
func matchApp(apps []driver.App, name string) (driver.App, bool) {
	m := findApp(apps, name)
	return m.app, m.ok
}

// findApp finds an app by id, then by its name or an alias, then by a
// well-known name. Failing those, apps whose name or alias holds the name
// are only similar. With no name to go on at all, as an English name on a
// phone in another language ("Calculator" for 计算器), the parts of the
// package or bundle ids are tried (com.google.android.calculator).
func findApp(apps []driver.App, name string) appMatch {
	name = strings.TrimSpace(name)
	for _, a := range apps {
		if a.ID == name {
			return appMatch{app: a, ok: true}
		}
	}
	q := strings.ToLower(name)
	if q == "" {
		return appMatch{}
	}
	var exact, part []driver.App
	for _, a := range apps {
		switch {
		case appNamed(a, q, func(n string) bool { return n == q }):
			exact = append(exact, a)
		case appNamed(a, q, func(n string) bool { return strings.Contains(n, q) }):
			part = append(part, a)
		}
	}
	if len(exact) > 0 {
		if a, ok := pickApp(exact); ok {
			return appMatch{app: a, ok: true}
		}
		return appMatch{similar: exact}
	}
	if ids := knownApps[q]; len(ids) > 0 {
		var known []driver.App
		for _, a := range apps {
			if slices.Contains(ids, a.ID) {
				known = append(known, a)
			}
		}
		if len(known) == 1 {
			return appMatch{app: known[0], ok: true}
		}
	}
	if len(part) > 0 {
		return appMatch{similar: part}
	}
	byID := idMatches(apps, q)
	if a, ok := pickApp(byID); ok {
		return appMatch{app: a, ok: true}
	}
	return appMatch{similar: byID}
}

// appNamed reports whether an app's name or one of its aliases, in lower
// case, passes is.
func appNamed(a driver.App, q string, is func(string) bool) bool {
	if is(strings.ToLower(a.Name)) {
		return true
	}
	for _, al := range a.Aliases {
		if is(strings.ToLower(al)) {
			return true
		}
	}
	return false
}

// pickApp returns the only app of a list, or else its only user app.
func pickApp(list []driver.App) (driver.App, bool) {
	if len(list) == 1 {
		return list[0], true
	}
	var user []driver.App
	for _, a := range list {
		if !a.System {
			user = append(user, a)
		}
	}
	if len(user) == 1 {
		return user[0], true
	}
	return driver.App{}, false
}

// idMatches returns the apps whose id has a part equal to q, or else a
// part that contains it ("clock" in com.google.android.deskclock). q is
// lower case; parts shorter than four letters only match whole.
func idMatches(apps []driver.App, q string) []driver.App {
	q = strings.ReplaceAll(q, " ", "")
	if len(q) < 3 {
		return nil
	}
	var whole, part []driver.App
	for _, a := range apps {
		var isWhole, isPart bool
		for i, seg := range strings.Split(strings.ToLower(a.ID), ".") {
			if i == 0 && (seg == "com" || seg == "org" || seg == "net" || seg == "app") {
				continue
			}
			if seg == q {
				isWhole = true
				break
			}
			if len(q) >= 4 && strings.Contains(seg, q) {
				isPart = true
			}
		}
		if isWhole {
			whole = append(whole, a)
		} else if isPart {
			part = append(part, a)
		}
	}
	if len(whole) > 0 {
		return whole
	}
	return part
}

// appList names apps for the agent: "微信读书 (com.tencent.weread)", at most
// five.
func appList(apps []driver.App) string {
	var parts []string
	for i, a := range apps {
		if i == 5 {
			parts = append(parts, fmt.Sprintf("and %d more", len(apps)-5))
			break
		}
		name := a.Name
		if len(a.Aliases) > 0 {
			name += " · " + strings.Join(a.Aliases, " · ")
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", name, a.ID))
	}
	return strings.Join(parts, ", ")
}
