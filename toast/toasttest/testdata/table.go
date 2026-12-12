// Package testdata is the fixture kind table toast's tests and the always-on
// kit share: one kind per shape, in English and Japanese, with the date and
// list forms, 4-byte-rune samples and the Europe/Paris clock changes.
package testdata

import (
	"time"

	"github.com/cplieger/go/toast"
)

// The fixture's kinds.
const (
	KindImport         = "import.done"               // an event with a Time fact
	KindArrDown        = "arr.unreachable"           // a condition with Material and Hold
	KindDiskFull       = "disk.full"                 // a RaiseAfterClear condition
	KindReleaseFold    = "release.burst"             // a burst fold by arr, labelled, listing series
	KindReleaseBetter  = "release.better"            // a member, counted under its own key
	KindReleaseUpgrade = "release.upgrade"           // a member counted with KindReleaseBetter
	KindReleaseGone    = "release.gone"              // a member under another count key
	KindReviewFold     = "review.hourly"             // a window fold on an aligned hour
	KindReview         = "review.requested"          // its member, filtered by owner
	KindPushFailed     = "push.failed"               // an event filtered by owner
	KindPickDigest     = "pick.daily"                // a digest by time that carries
	KindPick           = "pick.waiting"              // its member
	KindRoundDigest    = "round.digest"              // a digest by event
	KindRound          = "round.result"              // its member
	KindItemStalled    = "item.stalled"              // a condition sharing subjects with KindItemFailed
	KindItemFailed     = "item.failed"               // an event sharing subjects with KindItemStalled
	KindMention        = "mention"                   // a Private kind
	KindPassword       = "security.password_changed" // LockedBoth
	KindSession        = "security.session_new"      // LockedBoth
)

// The fixture's presets, quietest first, its categories and its filter.
const (
	PresetEssential  = "essential"
	PresetStandard   = "standard"
	PresetEverything = "everything"
	CategoryJobs     = "jobs"
	CategorySecurity = "account_security"
	FilterOwner      = "owner"
)

// FactDays are the fact times' distances from the clock, in days, one per
// date form: today, within the week, the same year, another year.
var FactDays = [...]int{0, 3, 10, 400}

// Paris answers the Europe/Paris zone the daylight-saving cases run in.
func Paris() *time.Location {
	loc, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		panic(err)
	}
	return loc
}

// SpringStart is 29 Mar 2026 01:30 in Paris, half an hour before the clocks
// go forward.
func SpringStart() time.Time { return time.Date(2026, time.March, 29, 1, 30, 0, 0, Paris()) }

// AutumnStart is 25 Oct 2026 01:30 in Paris, an hour and a half before the
// clocks go back.
func AutumnStart() time.Time { return time.Date(2026, time.October, 25, 1, 30, 0, 0, Paris()) }

// emoji is a 4-byte rune, so the samples reach the payload's byte worst case.
const emoji = "🎬"

// Table answers a fresh copy of the fixture table, so a test may change it.
func Table() *toast.Table {
	return &toast.Table{
		Default: PresetStandard,
		Categories: []toast.Category{
			{ID: CategoryJobs, Label: "category.jobs"},
			{ID: CategorySecurity, Label: "category.security"},
		},
		Presets: []toast.Preset{
			{ID: PresetEssential, Label: "preset.essential", Description: "preset.essential.description"},
			{ID: PresetStandard, Label: "preset.standard", Description: "preset.standard.description"},
			{ID: PresetEverything, Label: "preset.everything", Description: "preset.everything.description"},
		},
		Filters: []toast.Filter{{ID: FilterOwner, Label: "filter.owner"}},
		Kinds:   kinds(),
		Words: toast.Words{
			Default:  "en",
			Entries:  map[string]map[string]toast.Entry{"en": english(), "ja": japanese()},
			Lists:    map[string]toast.ListForms{"en": englishLists, "ja": japaneseLists},
			Dates:    map[string]toast.DateForms{"en": englishDates, "ja": japaneseDates},
			Late:     map[string]toast.LateForms{"en": englishLate, "ja": japaneseLate},
			Fallback: map[string]toast.Entry{"en": {Title: "Fixture has an update", Body: "Open Fixture to see it."}, "ja": {Title: "Fixtureに更新があります", Body: "Fixtureを開いて確認してください。"}},
			Locked:   map[string]toast.Entry{"en": {Title: "Account security notice", Body: "Open Fixture to see it."}, "ja": {Title: "アカウントのセキュリティ通知", Body: "Fixtureを開いて確認してください。"}},
			Capped: map[string]toast.Entry{
				"en": {Title: "1 more toast from {app}", TitleOther: "{n} more toasts from {app}", Body: "Open {app} to see it.", BodyOther: "Open {app} to see them."},
				"ja": {Title: "{app}からさらに1件", TitleOther: "{app}からさらに{n}件", Body: "{app}を開いて確認してください。"},
			},
		},
	}
}

func kinds() []toast.Kind {
	release := []toast.Fact{{Name: "arr", Cap: 24}, {Name: "arr_name", Cap: 24}, {Name: "series", Cap: 28}}
	review := []toast.Fact{{Name: "owner", Cap: 39}, {Name: "owner_login", Cap: 24}, {Name: "repo", Cap: 24}}
	return []toast.Kind{
		{
			Name: KindImport, Label: "label.import", Level: toast.Info, Tone: toast.ToneSuccess, Category: CategoryJobs, Preset: PresetEverything,
			Receivers: toast.RuleStarter, Read: "jobs.read", Route: "/jobs/{job}", Words: KindImport,
			Facts: []toast.Fact{{Name: "job", Cap: 12}, {Name: "series", Cap: 28}, {Name: "finished", Cap: 16, Time: true}},
			Why:   "the person started the import",
		},
		{
			Name: KindArrDown, Label: "label.arr_down", Level: toast.Important, Category: CategoryJobs, Preset: PresetEssential,
			Receivers: toast.RuleRole, Read: "arrs.read", Route: "/arrs/{arr}", Words: KindArrDown,
			Facts: []toast.Fact{{Name: "arr", Cap: 24}, {Name: "code", Cap: 24}}, Material: []string{"code"}, Hold: 5 * time.Minute,
			Why: "admins fix an arr connection",
		},
		{
			Name: KindDiskFull, Label: "label.disk_full", Level: toast.Critical, Category: CategoryJobs, Preset: PresetEssential,
			Receivers: toast.RuleRole, Read: "system.read", Route: "/system/{volume}", Words: KindDiskFull,
			Facts: []toast.Fact{{Name: "volume", Cap: 24}}, RaiseAfterClear: true,
			Why: "admins free the disk",
		},
		{
			Name: KindReleaseFold, Label: "label.release_fold", Level: toast.Info, Category: CategoryJobs, Preset: PresetStandard, Read: "releases.read",
			Route: "/arrs/{arr}/releases", Subject: "release:{arr}:{window}", Words: KindReleaseFold,
			Fold: &toast.Fold{Group: toast.Group{By: "arr", Label: "arr_name", List: "series"}, Mode: toast.FoldBurst, Window: 10 * time.Minute},
			Why:  "a burst of release findings for one arr",
		},
		{
			Name: KindReleaseBetter, Label: "label.release_better", Level: toast.Info, Category: CategoryJobs, Preset: PresetStandard,
			Receivers: toast.RuleRole, Read: "releases.read", Route: "/arrs/{arr}/releases", Words: KindReleaseBetter,
			Into: KindReleaseFold, Facts: release, Why: "a better release for a watched series",
		},
		{
			Name: KindReleaseUpgrade, Label: "label.release_upgrade", Level: toast.Info, Category: CategoryJobs, Preset: PresetStandard,
			Receivers: toast.RuleRole, Read: "releases.read", Route: "/arrs/{arr}/releases", Words: KindReleaseUpgrade,
			Into: KindReleaseFold, Count: KindReleaseBetter, Facts: release, Why: "an upgrade counts as a better release",
		},
		{
			Name: KindReleaseGone, Label: "label.release_gone", Level: toast.Info, Category: CategoryJobs, Preset: PresetStandard,
			Receivers: toast.RuleRole, Read: "releases.read", Route: "/arrs/{arr}/releases", Words: KindReleaseGone,
			Into: KindReleaseFold, Facts: release, Why: "a release left the indexer",
		},
		{
			Name: KindReviewFold, Label: "label.review_fold", Level: toast.Info, Category: CategoryJobs, Preset: PresetStandard, Read: "reviews.read",
			Route: "/reviews/{owner}", Subject: "review:{owner}:{window}", Words: KindReviewFold,
			Fold: &toast.Fold{Group: toast.Group{By: "owner", Label: "owner_login"}, Mode: toast.FoldWindow, Window: time.Hour, Align: true},
			Why:  "review requests per owner, hourly",
		},
		{
			Name: KindReview, Label: "label.review", Level: toast.Info, Category: CategoryJobs, Preset: PresetEverything,
			Receivers: toast.RulePerson, Read: "reviews.read", Route: "/reviews/{owner}", Words: KindReview,
			Into: KindReviewFold, Filter: FilterOwner, Facts: review, Why: "the person was asked to review",
		},
		{
			Name: KindPushFailed, Label: "label.push_failed", Level: toast.Important, Category: CategoryJobs, Preset: PresetStandard,
			Receivers: toast.RulePerson, Read: "reviews.read", Route: "/repos/{repo}", Words: KindPushFailed,
			Filter: FilterOwner, Facts: []toast.Fact{review[0], review[2]}, Why: "the person's push to an owner's repo failed",
		},
		{
			Name: KindPickDigest, Label: "label.pick_digest", Level: toast.Info, Category: CategoryJobs, Preset: PresetStandard, Read: "picks.read",
			Route: "/picks", Subject: "picks:{date}", Words: KindPickDigest,
			Digest: &toast.Digest{Group: toast.Group{List: "series", Show: 3}, At: toast.LocalTime{Hour: 8, Minute: 30}, Carry: true},
			Why:    "the picks that wait on the person",
		},
		{
			Name: KindPick, Label: "label.pick", Level: toast.Info, Category: CategoryJobs, Preset: PresetStandard,
			Receivers: toast.RulePerson, Read: "picks.read", Route: "/picks", Words: KindPick,
			Into: KindPickDigest, Facts: []toast.Fact{{Name: "series", Cap: 28}}, Why: "a pick waits on the person",
		},
		{
			Name: KindRoundDigest, Label: "label.round_digest", Level: toast.Info, Category: CategoryJobs, Preset: PresetEverything, Read: "rounds.read",
			Route: "/rounds/{profile}", Subject: "round:{profile}:{date}", Words: KindRoundDigest,
			Digest: &toast.Digest{Group: toast.Group{By: "profile"}, Event: true, Fallback: toast.LocalTime{Hour: 21}},
			Why:    "a round of the person's profile ended",
		},
		{
			Name: KindRound, Label: "label.round", Level: toast.Info, Category: CategoryJobs, Preset: PresetEverything,
			Receivers: toast.RulePerson, Read: "rounds.read", Route: "/rounds/{profile}", Words: KindRound,
			Into: KindRoundDigest, Facts: []toast.Fact{{Name: "profile", Cap: 24}, {Name: "title", Cap: 28}},
			Why: "one item of the round finished",
		},
		{
			Name: KindItemStalled, Label: "label.item_stalled", Level: toast.Important, Category: CategoryJobs, Preset: PresetStandard,
			Receivers: toast.RuleStarter, Read: "jobs.read", Route: "/items/{item}", Words: KindItemStalled,
			Facts: []toast.Fact{{Name: "item", Cap: 28}, {Name: "stage", Cap: 16}}, Material: []string{"stage"},
			Why: "the person's item stopped moving",
		},
		{
			Name: KindItemFailed, Label: "label.item_failed", Level: toast.Important, Tone: toast.ToneDanger, Category: CategoryJobs, Preset: PresetEssential,
			Receivers: toast.RuleStarter, Read: "jobs.read", Route: "/items/{item}", Words: KindItemFailed,
			Facts: []toast.Fact{{Name: "item", Cap: 28}}, Why: "the person's item failed",
		},
		{
			Name: KindMention, Label: "label.mention", Level: toast.Important, Category: CategoryJobs, Preset: PresetEssential,
			Receivers: toast.RulePerson, Read: "posts.read", Route: "/posts/{post}", Words: KindMention, Private: KindMention + ".private",
			Facts: []toast.Fact{{Name: "author", Cap: 24}, {Name: "post", Cap: 12}}, Why: "someone named the person",
		},
		{
			Name: KindPassword, Label: "label.password", Level: toast.Critical, Category: CategorySecurity, Preset: PresetEssential, Locked: toast.LockedBoth,
			Receivers: toast.RuleHolder, Read: "account.read", Route: "/settings/security", Words: KindPassword,
			Why: "the holder's password changed",
		},
		{
			Name: KindSession, Label: "label.session", Level: toast.Critical, Category: CategorySecurity, Preset: PresetEssential, Locked: toast.LockedBoth,
			Receivers: toast.RuleHolder, Read: "account.read", Route: "/settings/security", Words: KindSession,
			Facts: []toast.Fact{{Name: "client", Cap: 32}}, Why: "a new session signed in to the holder's account",
		},
	}
}

var (
	finished    = time.Date(2025, time.December, 17, 21, 14, 0, 0, time.UTC)
	longSeries  = emoji + " The Extraordinarily Long Series Name " + emoji
	releaseFact = map[string]any{"series": longSeries}
)

func english() map[string]toast.Entry {
	return map[string]toast.Entry{
		KindImport: {
			Title: "Imported {series}", Body: "Finished {finished}, job {job}.", Action: "Open",
			Samples: []map[string]any{{"series": longSeries, "job": "job-0000001", "finished": finished}},
		},
		KindArrDown: {
			Title: "{arr} is unreachable", Body: "It answered {code}. Check its address and key.", Action: "Open",
			Samples: []map[string]any{{"arr": "Sonarr 4K on the far host", "code": "connection_refused_x"}},
		},
		KindDiskFull: {Title: "Disk {volume} is full", Body: "Free space on it so jobs can run.", Action: "Open"},
		KindReleaseFold: {
			Title: "{counts} in {arr}", Body: "For {list}.", TitleOther: "{counts} in {arr}", BodyOther: "For {list}.",
			Samples: []map[string]any{{"counts": "12 better releases and 3 gone", "arr": "Sonarr", "list": "Series one, Series two and 9 more"}},
		},
		KindReleaseBetter:  {Title: "Better release", Body: "{series} has a better release.", CountOne: "{n} better release", CountOther: "{n} better releases", Samples: []map[string]any{releaseFact}},
		KindReleaseUpgrade: {Title: "Upgrade found", Body: "{series} can be upgraded.", Samples: []map[string]any{releaseFact}},
		KindReleaseGone:    {Title: "Release gone", Body: "{series} lost its release.", CountOne: "{n} gone", CountOther: "{n} gone", Samples: []map[string]any{releaseFact}},
		KindReviewFold: {
			Title: "A review request for {owner}", Body: "Since {start}: {counts}.",
			TitleOther: "{n} review requests for {owner}", BodyOther: "Since {start}: {counts}.",
		},
		KindReview: {
			Title: "Review requested", Body: "On {repo}.", Action: "Review",
			CountOne: "{n} review request", CountOther: "{n} review requests",
		},
		KindPushFailed: {Title: "Push failed", Body: "Your push to {repo} was refused.", Action: "Open"},
		KindPickDigest: {
			Title: "A pick to make", Body: "{list} waits on a choice.",
			TitleOther: "{n} picks to make", BodyOther: "{list} wait on a choice.",
		},
		KindPick:                       {Title: "A pick to make", Body: "{series} waits on a choice.", CountOne: "{n} pick", CountOther: "{n} picks"},
		KindRoundDigest:                {Title: "Round done in {profile}", Body: "{counts}.", TitleOther: "Round done in {profile}", BodyOther: "{counts}."},
		KindRound:                      {Title: "{title} finished", Body: "In {profile}.", CountOne: "{n} item finished", CountOther: "{n} items finished"},
		KindItemStalled:                {Title: "{item} stalled", Body: "It stopped at {stage}.", Action: "Open"},
		KindItemFailed:                 {Title: "{item} failed", Body: "Open it to see why.", Action: "Open"},
		KindMention:                    {Title: "{author} mentioned you", Body: "In post {post}. Open it to read and reply.", Action: "Open"},
		KindMention + ".private":       {Title: "Someone mentioned you", Body: "Open it to read and reply.", Action: "Open"},
		KindPassword:                   {Title: "Your password changed", Body: "Not you? Tell the person who runs this install."},
		KindSession:                    {Title: "A new sign-in", Body: "From {client}. Not you? Open Security now.", Action: "Review"},
		"label.item_failed":            {Title: "Item failed"},
		"label.import":                 {Title: "Import finished"},
		"label.arr_down":               {Title: "Arr unreachable"},
		"label.disk_full":              {Title: "Disk full"},
		"label.release_fold":           {Title: "Release findings"},
		"label.release_better":         {Title: "Better release found"},
		"label.release_upgrade":        {Title: "Upgrade available"},
		"label.release_gone":           {Title: "Release gone"},
		"label.review_fold":            {Title: "Hourly review requests"},
		"label.push_failed":            {Title: "Push failed"},
		"label.pick_digest":            {Title: "Daily picks"},
		"label.pick":                   {Title: "Pick waiting"},
		"label.round_digest":           {Title: "Round summary"},
		"label.round":                  {Title: "Round result"},
		"label.item_stalled":           {Title: "Item stalled"},
		"label.mention":                {Title: "Mention"},
		"label.password":               {Title: "Password changed"},
		"label.session":                {Title: "New sign-in"},
		"label.review":                 {Title: "Review requested"},
		"category.jobs":                {Title: "Jobs"},
		"category.security":            {Title: "Account security"},
		"preset.essential":             {Title: "Essential"},
		"preset.essential.description": {Title: "What needs you."},
		"filter.owner":                 {Title: "Owner"},
	}
}

func japanese() map[string]toast.Entry {
	return map[string]toast.Entry{
		KindImport: {
			Title: "{series}を取り込みました", Body: "{finished}に完了、ジョブ{job}。", Action: "開く",
			Samples: []map[string]any{{"series": longSeries, "job": "job-0000001", "finished": finished}},
		},
		KindArrDown:     {Title: "{arr}に接続できません", Body: "応答は{code}でした。アドレスとキーを確認してください。", Action: "開く"},
		KindDiskFull:    {Title: "ディスク{volume}が満杯です", Body: "ジョブを続けるには空き容量を作ってください。", Action: "開く"},
		KindReleaseFold: {Title: "{arr}: {counts}", Body: "{list}。", TitleOther: "{arr}: {counts}", BodyOther: "{list}。"},
		KindReleaseBetter: {
			Title: "より良いリリース", Body: "{series}により良いリリースがあります。",
			CountOne: "より良いリリース{n}件", CountOther: "より良いリリース{n}件", Samples: []map[string]any{releaseFact},
		},
		KindReleaseUpgrade: {Title: "アップグレードがあります", Body: "{series}をアップグレードできます。", Samples: []map[string]any{releaseFact}},
		KindReleaseGone:    {Title: "リリースが消えました", Body: "{series}のリリースが消えました。", CountOne: "消えたもの{n}件", CountOther: "消えたもの{n}件"},
		KindReviewFold: {
			Title: "{owner}のレビュー依頼", Body: "{start}から: {counts}。",
			TitleOther: "{owner}のレビュー依頼{n}件", BodyOther: "{start}から: {counts}。",
		},
		KindReview:               {Title: "レビュー依頼", Body: "{repo}で。", Action: "レビュー", CountOne: "レビュー依頼{n}件", CountOther: "レビュー依頼{n}件"},
		KindPushFailed:           {Title: "プッシュに失敗しました", Body: "{repo}へのプッシュが拒否されました。", Action: "開く"},
		KindPickDigest:           {Title: "選択待ちが1件", Body: "{list}が選択を待っています。", TitleOther: "選択待ちが{n}件", BodyOther: "{list}が選択を待っています。"},
		KindPick:                 {Title: "選択待ち", Body: "{series}が選択を待っています。", CountOne: "選択待ち{n}件", CountOther: "選択待ち{n}件"},
		KindRoundDigest:          {Title: "{profile}のラウンド完了", Body: "{counts}。", TitleOther: "{profile}のラウンド完了", BodyOther: "{counts}。"},
		KindRound:                {Title: "{title}が完了しました", Body: "{profile}で。", CountOne: "完了{n}件", CountOther: "完了{n}件"},
		KindItemStalled:          {Title: "{item}が停止しました", Body: "{stage}で止まりました。", Action: "開く"},
		KindItemFailed:           {Title: "{item}が失敗しました", Body: "開いて理由を確認してください。", Action: "開く"},
		KindMention:              {Title: "{author}さんがあなたに言及しました", Body: "投稿{post}で。開いて読んで返信してください。", Action: "開く"},
		KindMention + ".private": {Title: "誰かがあなたに言及しました", Body: "開いて読んで返信してください。", Action: "開く"},
		KindPassword:             {Title: "パスワードが変更されました", Body: "心当たりがなければ、管理者に連絡してください。"},
		KindSession:              {Title: "新しいサインイン", Body: "{client}から。心当たりがなければセキュリティを開いてください。", Action: "確認"},
		"label.item_failed":      {Title: "項目の失敗"},
		"category.jobs":          {Title: "ジョブ"},
	}
}

var (
	englishLists  = toast.ListForms{Two: "{0} and {1}", Middle: "{0}, {1}", End: "{0} and {1}", More: "{list} and {more} more"}
	japaneseLists = toast.ListForms{Two: "{0}と{1}", Middle: "{0}、{1}", End: "{0}、{1}", More: "{list}ほか{more}件"}
	englishDates  = toast.DateForms{
		Weekdays: [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"},
		Months:   [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"},
		Week:     "{weekday} {time}", Date: "{day} {month}", Year: "{day} {month} {year}",
	}
	japaneseDates = toast.DateForms{
		Weekdays: [7]string{"日", "月", "火", "水", "木", "金", "土"},
		Months:   [12]string{"1月", "2月", "3月", "4月", "5月", "6月", "7月", "8月", "9月", "10月", "11月", "12月"},
		Week:     "{weekday} {time}", Date: "{month}{day}日", Year: "{year}年{month}{day}日",
	}
	englishLate  = toast.LateForms{TitleOne: "Late: {title}", TitleOther: "{n} late notices", BodyOne: "Sent while you were away.", BodyOther: "{n} sent while you were away."}
	japaneseLate = toast.LateForms{TitleOne: "遅延: {title}", TitleOther: "遅れた通知{n}件", BodyOne: "不在の間に送信されました。", BodyOther: "不在の間に{n}件送信されました。"}
)
