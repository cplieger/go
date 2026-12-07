package secretscan

import "strings"

// part is one piece of a true case: fixed text, or n characters generated
// from charset, a list of single bytes and lo-hi ranges.
type part struct {
	text    string
	charset string
	n       int
}

func lit(s string) part { return part{text: s} }

func gen(n int, charset string) part { return part{n: n, charset: charset} }

// assemble builds a true case at test time, so the repository holds no
// string shaped like a provider's token: GitHub's push protection and secret
// scanning match on shape alone. Generated characters step through their
// charset by a stride coprime with its size, carried across parts, so each
// body is fixed, varied and of high enough entropy for the gated rules.
func assemble(parts []part) string {
	var b strings.Builder
	k := 0
	for _, p := range parts {
		if p.n == 0 {
			b.WriteString(p.text)
			continue
		}
		cs := expand(p.charset)
		step := stride(len(cs))
		for range p.n {
			b.WriteByte(cs[k*step%len(cs)])
			k++
		}
	}
	return b.String()
}

func expand(spec string) []byte {
	var cs []byte
	for i := 0; i < len(spec); i++ {
		if i+2 < len(spec) && spec[i+1] == '-' {
			for c := spec[i]; c <= spec[i+2]; c++ {
				cs = append(cs, c)
			}
			i += 2
			continue
		}
		cs = append(cs, spec[i])
	}
	return cs
}

func stride(n int) int {
	for _, s := range []int{7, 11, 13, 17, 19, 23} {
		if n%s != 0 {
			return s
		}
	}
	return 1
}

type trueCase struct {
	rule  string
	parts []part
}

// trueCases holds one case per rule in rules_gen.go, each matched by its own
// rule; TestTrueCasesComplete enforces both. A case whose rule an earlier
// rule shadows, such as gitlab-pat-routable behind gitlab-pat, records the
// earlier rule in testdata/golden.json. A case that is all fixed text is
// split across two lit parts, so its source line matches no rule either.
var trueCases = []trueCase{
	{"1password-secret-key", []part{lit("A3-"), gen(6, "0-9A-Z"), lit("-"), gen(11, "0-9A-Z"), lit("-"), gen(5, "0-9A-Z"), lit("-"), gen(5, "0-9A-Z"), lit("-"), gen(5, "0-9A-Z")}},
	{"1password-service-account-token", []part{lit("ops_eyJ"), gen(250, "+/-9A-Za-z"), lit("")}},
	{"adafruit-api-key", []part{lit("ADAFRUIT="), gen(32, "0-9A-Z_a-z"), lit("\"")}},
	{"adobe-client-id", []part{lit("ADOBE="), gen(32, "0-9A-Fa-f"), lit("\"")}},
	{"adobe-client-secret", []part{lit("p8e-"), gen(32, "0-9A-Za-z"), lit("\"")}},
	{"age-secret-key", []part{lit("AGE-SECRET-KEY-1"), gen(58, "02-9AC-HJ-NP-Z")}},
	{"airtable-api-key", []part{lit("AIRTABLE="), gen(17, "0-9A-Za-z"), lit("\"")}},
	{"airtable-personnal-access-token", []part{lit("airtable pat"), gen(14, "0-9A-Za-z"), lit("."), gen(64, "0-9a-f")}},
	{"algolia-api-key", []part{lit("ALGOLIA="), gen(32, "0-9A-Za-z"), lit("\"")}},
	{"alibaba-access-key-id", []part{lit("LTAI"), gen(20, "0-9A-Za-z"), lit("\"")}},
	{"alibaba-secret-key", []part{lit("ALIBABA="), gen(30, "0-9A-Za-z"), lit("\"")}},
	{"anthropic-admin-api-key", []part{lit("sk-ant-admin01-"), gen(93, "0-9A-Z_a-z"), lit("AA\"")}},
	{"anthropic-api-key", []part{lit("sk-ant-api03-"), gen(93, "0-9A-Z_a-z"), lit("AA\"")}},
	{"artifactory-api-key", []part{lit("AKCp"), gen(69, "0-9A-Za-z")}},
	{"artifactory-reference-token", []part{lit("cmVmd"), gen(59, "0-9A-Za-z")}},
	{"asana-client-id", []part{lit("ASANA="), gen(16, "0-9"), lit("\"")}},
	{"asana-client-secret", []part{lit("ASANA="), gen(32, "0-9A-Za-z"), lit("\"")}},
	{"atlassian-api-token", []part{lit("ATLASSIAN="), gen(20, "0-9A-Za-z"), gen(4, "0-9A-Fa-f"), lit("\"")}},
	{"authress-service-client-access-key", []part{lit("sc_"), gen(20, "0-9A-Za-z"), lit("."), gen(4, "0-9A-Za-z"), lit(".acc_"), gen(20, "0-9A-Za-z"), lit("."), gen(30, "+/-9=A-Z_a-z"), lit("\"")}},
	{"aws-access-token", []part{lit("A3TA"), gen(16, "2-7A-Z")}},
	{"aws-amazon-bedrock-api-key-long-lived", []part{lit("ABSK"), gen(109, "+/-9A-Za-z"), lit("\"")}},
	{"aws-amazon-bedrock-api-key-short-lived", []part{lit("bedrock-api-key-"), lit("YmVkcm9jay5hbWF6b25hd3MuY29t")}},
	{"azure-ad-client-secret", []part{gen(3, ".0-9A-Z_a-z~"), lit("0Q~"), gen(31, ".0-9A-Z_a-z~")}},
	{"beamer-api-token", []part{lit("BEAMER=B_"), gen(44, "0-9=A-Z_a-z"), lit("\"")}},
	{"bitbucket-client-id", []part{lit("BITBUCKET="), gen(32, "0-9A-Za-z"), lit("\"")}},
	{"bitbucket-client-secret", []part{lit("BITBUCKET="), gen(64, "0-9=A-Z_a-z"), lit("\"")}},
	{"bittrex-access-key", []part{lit("BITTREX="), gen(32, "0-9A-Za-z"), lit("\"")}},
	{"bittrex-secret-key", []part{lit("BITTREX="), gen(32, "0-9A-Za-z"), lit("\"")}},
	{"cisco-meraki-api-key", []part{lit("Meraki="), gen(40, "0-9a-f"), lit("\"")}},
	{"clickhouse-cloud-api-secret-key", []part{lit("4b1d"), gen(38, "0-9A-Za-z")}},
	{"clojars-api-token", []part{lit("CLOJARS_"), gen(60, "0-9A-Za-z")}},
	{"cloudflare-api-key", []part{lit("CLOUDFLARE="), gen(40, "0-9A-Z_a-z"), lit("\"")}},
	{"cloudflare-global-api-key", []part{lit("CLOUDFLARE="), gen(37, "0-9A-Fa-f"), lit("\"")}},
	{"cloudflare-origin-ca-key", []part{lit("v1.0-"), gen(24, "0-9a-f"), lit("-"), gen(146, "0-9a-f"), lit("\"")}},
	{"codecov-access-token", []part{lit("CODECOV="), gen(32, "0-9A-Za-z"), lit("\"")}},
	{"cohere-api-token", []part{lit("COHERE="), gen(40, "0-9A-Za-z"), lit("\"")}},
	{"coinbase-access-token", []part{lit("COINBASE="), gen(64, "0-9A-Z_a-z"), lit("\"")}},
	{"confluent-access-token", []part{lit("CONFLUENT="), gen(16, "0-9A-Za-z"), lit("\"")}},
	{"confluent-secret-key", []part{lit("CONFLUENT="), gen(64, "0-9A-Za-z"), lit("\"")}},
	{"contentful-delivery-api-token", []part{lit("CONTENTFUL="), gen(43, "0-9=A-Z_a-z"), lit("\"")}},
	{"curl-auth-header", []part{lit("curl -H=\"AUTHORIZATION:BASIC "), gen(20, "+/-9A-Za-z"), lit("\"")}},
	{"curl-auth-user", []part{lit("curl -u=\":"), gen(20, "!#-~"), lit("\" ")}},
	{"databricks-api-token", []part{lit("dapi"), gen(32, "0-9a-f"), lit("\"")}},
	{"datadog-access-token", []part{lit("DATADOG="), gen(40, "0-9A-Za-z"), lit("\"")}},
	{"defined-networking-api-token", []part{lit("DNKEY=DNKEY-"), gen(26, "0-9=A-Z_a-z"), lit("-"), gen(52, "0-9=A-Z_a-z"), lit("\"")}},
	{"digitalocean-access-token", []part{lit("doo_v1_"), gen(64, "0-9a-f"), lit("\"")}},
	{"digitalocean-pat", []part{lit("dop_v1_"), gen(64, "0-9a-f"), lit("\"")}},
	{"digitalocean-refresh-token", []part{lit("DOR_V1_"), gen(64, "0-9A-Fa-f"), lit("\"")}},
	{"discord-api-token", []part{lit("DISCORD="), gen(64, "0-9A-Fa-f"), lit("\"")}},
	{"discord-client-id", []part{lit("DISCORD="), gen(18, "0-9"), lit("\"")}},
	{"discord-client-secret", []part{lit("DISCORD="), gen(32, "0-9=A-Z_a-z"), lit("\"")}},
	{"doppler-api-token", []part{lit("dp.pt."), gen(43, "0-9A-Za-z")}},
	{"droneci-access-token", []part{lit("DRONECI="), gen(32, "0-9A-Za-z"), lit("\"")}},
	{"dropbox-api-token", []part{lit("DROPBOX="), gen(15, "0-9A-Za-z"), lit("\"")}},
	{"dropbox-long-lived-api-token", []part{lit("DROPBOX="), gen(11, "0-9A-Za-z"), lit("AAAAAAAAAA"), gen(43, "0-9=A-Z_a-z"), lit("\"")}},
	{"dropbox-short-lived-api-token", []part{lit("DROPBOX=SL."), gen(135, "0-9=A-Z_a-z"), lit("\"")}},
	{"duffel-api-token", []part{lit("duffel_test_"), gen(43, "0-9=A-Z_a-z")}},
	{"dynatrace-api-token", []part{lit("dt0c01."), gen(24, "0-9A-Za-z"), lit("."), gen(64, "0-9A-Za-z")}},
	{"easypost-api-token", []part{lit("EZAK"), gen(54, "0-9A-Za-z")}},
	{"easypost-test-api-token", []part{lit("EZTK"), gen(54, "0-9A-Za-z")}},
	{"etsy-access-token", []part{lit("ETSY="), gen(24, "0-9A-Za-z"), lit("\"")}},
	{"facebook-access-token", []part{lit("facebook "), gen(15, "0-9"), lit("%"), gen(27, "0-9A-Z_a-z"), lit("\"")}},
	{"facebook-page-access-token", []part{lit("EAAC"), gen(100, "0-9A-Za-z"), lit("\"")}},
	{"facebook-secret", []part{lit("FACEBOOK="), gen(32, "0-9A-Fa-f"), lit("\"")}},
	{"fastly-api-token", []part{lit("FASTLY="), gen(32, "0-9=A-Z_a-z"), lit("\"")}},
	{"finicity-api-token", []part{lit("FINICITY="), gen(32, "0-9A-Fa-f"), lit("\"")}},
	{"finicity-client-secret", []part{lit("FINICITY="), gen(20, "0-9A-Za-z"), lit("\"")}},
	{"finnhub-access-token", []part{lit("FINNHUB="), gen(20, "0-9A-Za-z"), lit("\"")}},
	{"flickr-access-token", []part{lit("FLICKR="), gen(32, "0-9A-Za-z"), lit("\"")}},
	{"flutterwave-encryption-key", []part{lit("FLWSECK_TEST-"), gen(12, "0-9A-Ha-h")}},
	{"flutterwave-public-key", []part{lit("FLWPUBK_TEST-"), gen(32, "0-9A-Ha-h"), lit("-X")}},
	{"flutterwave-secret-key", []part{lit("FLWSECK_TEST-"), gen(32, "0-9A-Ha-h"), lit("-X")}},
	{"flyio-access-token", []part{lit("fo1_"), gen(43, "0-9A-Z_a-z"), lit("\"")}},
	{"frameio-api-token", []part{lit("fio-u-"), gen(64, "0-9=A-Z_a-z")}},
	{"freshbooks-access-token", []part{lit("FRESHBOOKS="), gen(64, "0-9A-Za-z"), lit("\"")}},
	{"gcp-api-key", []part{lit("AIza"), gen(35, "0-9A-Z_a-z"), lit("\"")}},
	{"github-app-token", []part{lit("ghs_"), gen(36, "0-9A-Za-z")}},
	{"github-fine-grained-pat", []part{lit("github_pat_"), gen(82, "0-9A-Z_a-z")}},
	{"github-oauth", []part{lit("gho_"), gen(36, "0-9A-Za-z")}},
	{"github-pat", []part{lit("ghp_"), gen(36, "0-9A-Za-z")}},
	{"github-refresh-token", []part{lit("ghr_"), gen(36, "0-9A-Za-z")}},
	{"gitlab-cicd-job-token", []part{lit("glcbt-a_"), gen(20, "0-9A-Z_a-z")}},
	{"gitlab-deploy-token", []part{lit("gldt-"), gen(20, "0-9A-Z_a-z")}},
	{"gitlab-feature-flag-client-token", []part{lit("glffct-"), gen(20, "0-9A-Z_a-z")}},
	{"gitlab-feed-token", []part{lit("glft-"), gen(20, "0-9A-Z_a-z")}},
	{"gitlab-incoming-mail-token", []part{lit("glimt-"), gen(25, "0-9A-Z_a-z")}},
	{"gitlab-kubernetes-agent-token", []part{lit("glagent-"), gen(50, "0-9A-Z_a-z")}},
	{"gitlab-oauth-app-secret", []part{lit("gloas-"), gen(64, "0-9A-Z_a-z")}},
	{"gitlab-pat", []part{lit("glpat-"), gen(20, "0-9A-Z_a-z")}},
	{"gitlab-pat-routable", []part{lit("glpat-"), gen(27, "0-9A-Z_a-z"), lit(".aa"), gen(7, "0-9a-z")}},
	{"gitlab-ptt", []part{lit("glptt-"), gen(40, "0-9a-f")}},
	{"gitlab-rrt", []part{lit("GR1348941"), gen(20, "0-9A-Z_a-z")}},
	{"gitlab-runner-authentication-token", []part{lit("glrt-"), gen(20, "0-9A-Z_a-z")}},
	{"gitlab-runner-authentication-token-routable", []part{lit("glrt-t0_"), gen(27, "0-9A-Z_a-z"), lit(".aa"), gen(7, "0-9a-z")}},
	{"gitlab-scim-token", []part{lit("glsoat-"), gen(20, "0-9A-Z_a-z")}},
	{"gitlab-session-cookie", []part{lit("_gitlab_session="), gen(32, "0-9a-z")}},
	{"gitter-access-token", []part{lit("GITTER="), gen(40, "0-9A-Z_a-z"), lit("\"")}},
	{"gocardless-api-token", []part{lit("GOCARDLESS=LIVE_"), gen(40, "0-9=A-Z_a-z"), lit("\"")}},
	{"grafana-api-key", []part{lit("EYJRIJOI"), gen(70, "0-9A-Za-z"), lit("\"")}},
	{"grafana-cloud-api-token", []part{lit("GLC_"), gen(32, "+/-9A-Za-z"), lit("\"")}},
	{"grafana-service-account-token", []part{lit("GLSA_"), gen(32, "0-9A-Za-z"), lit("_"), gen(8, "0-9A-Fa-f"), lit("\"")}},
	{"harness-api-key", []part{lit("pat."), gen(22, "0-9A-Z_a-z"), lit("."), gen(24, "0-9A-Za-z"), lit("."), gen(20, "0-9A-Za-z")}},
	{"hashicorp-tf-api-token", []part{gen(14, "0-9A-Za-z"), lit(".atlasv1."), gen(60, "0-9=A-Z_a-z")}},
	{"heroku-api-key", []part{lit("HEROKU="), gen(8, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(12, "0-9A-Fa-f"), lit("\"")}},
	{"heroku-api-key-v2", []part{lit("HRKU-AA"), gen(58, "0-9A-Z_a-z"), lit("\"")}},
	{"hubspot-api-key", []part{lit("HUBSPOT="), gen(8, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(12, "0-9A-Fa-f"), lit("\"")}},
	{"huggingface-access-token", []part{lit("hf_"), gen(34, "A-Za-z"), lit("\"")}},
	{"huggingface-organization-api-token", []part{lit("api_org_"), gen(34, "A-Za-z"), lit("\"")}},
	{"infracost-api-token", []part{lit("ico-"), gen(32, "0-9A-Za-z"), lit("\"")}},
	{"intercom-api-key", []part{lit("INTERCOM="), gen(60, "0-9=A-Z_a-z"), lit("\"")}},
	{"intra42-client-secret", []part{lit("s-s4t2ud-"), gen(64, "0-9A-Fa-f"), lit("\"")}},
	{"jfrog-api-key", []part{lit("JFROG="), gen(73, "0-9A-Za-z"), lit("\"")}},
	{"jfrog-identity-token", []part{lit("JFROG="), gen(64, "0-9A-Za-z"), lit("\"")}},
	{"jwt", []part{lit("ey"), gen(20, "0-9A-Za-z"), lit(".ey"), gen(20, "/-9A-Z_a-z"), lit(".\"")}},
	{"jwt-base64", []part{lit("ZXlKaGJHY2lPaU"), gen(40, "+/-9A-Z_a-z"), lit("")}},
	{"kraken-access-token", []part{lit("KRAKEN="), gen(80, "+/-9=A-Z_a-z"), lit("\"")}},
	{"kucoin-access-token", []part{lit("KUCOIN="), gen(24, "0-9A-Fa-f"), lit("\"")}},
	{"kucoin-secret-key", []part{lit("KUCOIN="), gen(8, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(12, "0-9A-Fa-f"), lit("\"")}},
	{"launchdarkly-access-token", []part{lit("LAUNCHDARKLY="), gen(40, "0-9=A-Z_a-z"), lit("\"")}},
	{"linear-api-key", []part{lit("lin_api_"), gen(40, "0-9A-Za-z")}},
	{"linear-client-secret", []part{lit("LINEAR="), gen(32, "0-9A-Fa-f"), lit("\"")}},
	{"linkedin-client-id", []part{lit("LINKEDIN="), gen(14, "0-9A-Za-z"), lit("\"")}},
	{"linkedin-client-secret", []part{lit("LINKEDIN="), gen(16, "0-9A-Za-z"), lit("\"")}},
	{"lob-api-key", []part{lit("LOB=LIVE_"), gen(35, "0-9A-Fa-f"), lit("\"")}},
	{"lob-pub-api-key", []part{lit("LOB=TEST_PUB_"), gen(31, "0-9A-Fa-f"), lit("\"")}},
	{"looker-client-id", []part{lit("LOOKER="), gen(20, "0-9A-Za-z"), lit("\"")}},
	{"looker-client-secret", []part{lit("LOOKER="), gen(24, "0-9A-Za-z"), lit("\"")}},
	{"mailchimp-api-key", []part{lit("MAILCHIMPSDK.INITIALIZE="), gen(32, "0-9A-Fa-f"), lit("-US00\"")}},
	{"mailgun-private-api-token", []part{lit("MAILGUN=KEY-"), gen(32, "0-9A-Fa-f"), lit("\"")}},
	{"mailgun-pub-key", []part{lit("MAILGUN=PUBKEY-"), gen(32, "0-9A-Fa-f"), lit("\"")}},
	{"mailgun-signing-key", []part{lit("MAILGUN="), gen(32, "0-9A-Ha-h"), lit("-"), gen(8, "0-9A-Ha-h"), lit("-"), gen(8, "0-9A-Ha-h"), lit("\"")}},
	{"mapbox-api-token", []part{lit("MAPBOX=PK."), gen(60, "0-9A-Za-z"), lit("."), gen(22, "0-9A-Za-z"), lit("\"")}},
	{"mattermost-access-token", []part{lit("MATTERMOST="), gen(26, "0-9A-Za-z"), lit("\"")}},
	{"maxmind-license-key", []part{gen(6, "0-9A-Za-z"), lit("_"), gen(29, "0-9A-Za-z"), lit("_mmk\"")}},
	{"messagebird-api-token", []part{lit("MESSAGEBIRD="), gen(25, "0-9A-Za-z"), lit("\"")}},
	{"messagebird-client-id", []part{lit("MESSAGEBIRD="), gen(8, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(12, "0-9A-Fa-f"), lit("\"")}},
	{"microsoft-teams-webhook", []part{lit("https://a.webhook.office.com/webhookb2/"), gen(8, "0-9a-z"), lit("-"), gen(4, "0-9a-z"), lit("-"), gen(4, "0-9a-z"), lit("-"), gen(4, "0-9a-z"), lit("-"), gen(12, "0-9a-z"), lit("@"), gen(8, "0-9a-z"), lit("-"), gen(4, "0-9a-z"), lit("-"), gen(4, "0-9a-z"), lit("-"), gen(4, "0-9a-z"), lit("-"), gen(12, "0-9a-z"), lit("/IncomingWebhook/"), gen(32, "0-9a-z"), lit("/"), gen(8, "0-9a-z"), lit("-"), gen(4, "0-9a-z"), lit("-"), gen(4, "0-9a-z"), lit("-"), gen(4, "0-9a-z"), lit("-"), gen(12, "0-9a-z")}},
	{"netlify-access-token", []part{lit("NETLIFY="), gen(40, "0-9=A-Z_a-z"), lit("\"")}},
	{"new-relic-browser-api-token", []part{lit("NEW-RELIC=NRJS-"), gen(19, "0-9A-Fa-f"), lit("\"")}},
	{"new-relic-insert-key", []part{lit("NEW-RELIC=NRII-"), gen(32, "0-9A-Za-z"), lit("\"")}},
	{"new-relic-user-api-id", []part{lit("NEW-RELIC="), gen(64, "0-9A-Za-z"), lit("\"")}},
	{"new-relic-user-api-key", []part{lit("NEW-RELIC=NRAK-"), gen(27, "0-9A-Za-z"), lit("\"")}},
	{"notion-api-token", []part{lit("ntn_"), gen(11, "0-9"), gen(35, "0-9A-Za-z"), lit("\"")}},
	{"npm-access-token", []part{lit("NPM_"), gen(36, "0-9A-Za-z"), lit("\"")}},
	{"nytimes-access-token", []part{lit("NYTIMES="), gen(32, "0-9=A-Z_a-z"), lit("\"")}},
	{"octopus-deploy-api-key", []part{lit("API-"), gen(26, "0-9A-Z"), lit("\"")}},
	{"okta-access-token", []part{lit("Okta=00"), gen(40, "0-9=A-Z_a-z"), lit("\"")}},
	{"openai-api-key", []part{lit("sk-proj-"), gen(74, "0-9A-Z_a-z"), lit("T3BlbkFJ"), gen(74, "0-9A-Z_a-z"), lit("\"")}},
	{"openshift-user-token", []part{lit("sha256~"), gen(43, "0-9A-Z_a-z"), lit("\"")}},
	{"perplexity-api-key", []part{lit("pplx-"), gen(48, "0-9A-Za-z"), lit("\"")}},
	{"plaid-api-token", []part{lit("PLAID=ACCESS-SANDBOX-"), gen(8, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(12, "0-9A-Fa-f"), lit("\"")}},
	{"plaid-client-id", []part{lit("PLAID="), gen(24, "0-9A-Za-z"), lit("\"")}},
	{"plaid-secret-key", []part{lit("PLAID="), gen(30, "0-9A-Za-z"), lit("\"")}},
	{"planetscale-api-token", []part{lit("pscale_tkn_"), gen(32, ".0-9=A-Z_a-z"), lit("\"")}},
	{"planetscale-oauth-token", []part{lit("pscale_oauth_"), gen(32, ".0-9=A-Z_a-z"), lit("\"")}},
	{"planetscale-password", []part{lit("PSCALE_PW_"), gen(32, ".0-9=A-Z_a-z"), lit("\"")}},
	{"postman-api-token", []part{lit("PMAK-"), gen(24, "0-9A-Fa-f"), lit("-"), gen(34, "0-9A-Fa-f"), lit("\"")}},
	{"prefect-api-token", []part{lit("pnu_"), gen(36, "0-9A-Za-z"), lit("\"")}},
	{"private-key", []part{lit("-----BEGINPRIVATE KEY-----"), gen(64, "!-~"), lit("KEY-----")}},
	{"privateai-api-token", []part{lit("PRIVATEAI="), gen(32, "0-9a-z"), lit("\"")}},
	{"pulumi-api-token", []part{lit("pul-"), gen(40, "0-9a-f"), lit("\"")}},
	{"pypi-upload-token", []part{lit("pypi-AgEIcHlwaS5vcmc"), gen(50, "0-9A-Z_a-z")}},
	{"rapidapi-access-token", []part{lit("RAPIDAPI="), gen(50, "0-9A-Z_a-z"), lit("\"")}},
	{"readme-api-token", []part{lit("rdme_"), gen(70, "0-9a-z"), lit("\"")}},
	{"rubygems-api-token", []part{lit("rubygems_"), gen(48, "0-9a-f"), lit("\"")}},
	{"scalingo-api-token", []part{lit("tk-us-"), gen(48, "0-9A-Z_a-z"), lit("\"")}},
	{"sendbird-access-id", []part{lit("SENDBIRD="), gen(8, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(12, "0-9A-Fa-f"), lit("\"")}},
	{"sendbird-access-token", []part{lit("SENDBIRD="), gen(40, "0-9A-Fa-f"), lit("\"")}},
	{"sendgrid-api-token", []part{lit("SG."), gen(66, ".0-9=A-Z_a-z"), lit("\"")}},
	{"sendinblue-api-token", []part{lit("xkeysib-"), gen(64, "0-9a-f"), lit("-"), gen(16, "0-9A-Za-z"), lit("\"")}},
	{"sentry-access-token", []part{lit("SENTRY="), gen(64, "0-9A-Fa-f"), lit("\"")}},
	{"sentry-org-token", []part{lit("sntrys_eyJpYXQiO"), gen(10, "+/-9A-Za-z"), lit("LCJyZWdpb25fdXJs"), gen(10, "+/-9A-Za-z"), lit("_"), gen(43, "+/-9A-Za-z"), lit("\"")}},
	{"sentry-user-token", []part{lit("sntryu_"), gen(64, "0-9a-f"), lit("\"")}},
	{"settlemint-application-access-token", []part{lit("sm_aat_"), gen(16, "0-9A-Za-z"), lit("\"")}},
	{"settlemint-personal-access-token", []part{lit("sm_pat_"), gen(16, "0-9A-Za-z"), lit("\"")}},
	{"settlemint-service-access-token", []part{lit("sm_sat_"), gen(16, "0-9A-Za-z"), lit("\"")}},
	{"shippo-api-token", []part{lit("shippo_live_"), gen(40, "0-9A-Fa-f"), lit("\"")}},
	{"shopify-access-token", []part{lit("shpat_"), gen(32, "0-9A-Fa-f")}},
	{"shopify-custom-access-token", []part{lit("shpca_"), gen(32, "0-9A-Fa-f")}},
	{"shopify-private-app-access-token", []part{lit("shppa_"), gen(32, "0-9A-Fa-f")}},
	{"shopify-shared-secret", []part{lit("shpss_"), gen(32, "0-9A-Fa-f")}},
	{"sidekiq-secret", []part{lit("BUNDLE_ENTERPRISE__CONTRIBSYS__COM="), gen(8, "0-9A-Fa-f"), lit(":"), gen(8, "0-9A-Fa-f"), lit("\"")}},
	{"sidekiq-sensitive-url", []part{lit("HTTP://"), gen(8, "0-9A-Fa-f"), lit(":"), gen(8, "0-9A-Fa-f"), lit("@GEMS.CONTRIBSYS.COM#")}},
	{"slack-app-token", []part{lit("XAPP-"), lit("0-a-0-a")}},
	{"slack-bot-token", []part{lit("xoxb-"), gen(10, "0-9"), lit("-"), gen(10, "0-9")}},
	{"slack-config-access-token", []part{lit("XOXE.XOXB-0-"), gen(163, "0-9A-Za-z")}},
	{"slack-config-refresh-token", []part{lit("XOXE-0-"), gen(146, "0-9A-Za-z")}},
	{"slack-legacy-bot-token", []part{lit("xoxb-"), gen(8, "0-9"), lit("-"), gen(18, "0-9A-Za-z")}},
	{"slack-legacy-token", []part{lit("xoxo-"), lit("0-0-0-a")}},
	{"slack-legacy-workspace-token", []part{lit("xoxa-"), gen(8, "0-9A-Za-z")}},
	{"slack-user-token", []part{lit("xoxe-"), gen(10, "0-9"), lit("-"), gen(10, "0-9"), lit("-"), gen(10, "0-9"), lit("-"), gen(28, "0-9A-Za-z")}},
	{"slack-webhook-url", []part{lit("hooks.slack.com/services/"), gen(43, "+/-9A-Za-z")}},
	{"snyk-api-token", []part{lit("SNYKKEY="), gen(8, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(12, "0-9A-Fa-f"), lit("\"")}},
	{"sonar-api-token", []part{lit("SONARLOGIN="), gen(40, "0-9=A-Z_a-z"), lit("\"")}},
	{"sourcegraph-access-token", []part{lit("SGP_"), gen(16, "0-9A-Fa-f"), lit("_"), gen(40, "0-9A-Fa-f"), lit("\"")}},
	{"square-access-token", []part{lit("EAAA"), gen(22, "0-9A-Z_a-z"), lit("\"")}},
	{"squarespace-access-token", []part{lit("SQUARESPACE="), gen(8, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(4, "0-9A-Fa-f"), lit("-"), gen(12, "0-9A-Fa-f"), lit("\"")}},
	{"stripe-access-token", []part{lit("sk_test_"), gen(20, "0-9A-Za-z"), lit("\"")}},
	{"sumologic-access-id", []part{lit("Sumo=su"), gen(12, "0-9A-Za-z"), lit("\"")}},
	{"sumologic-access-token", []part{lit("Sumo="), gen(64, "0-9A-Za-z"), lit("\"")}},
	{"telegram-bot-api-token", []part{lit("TELEGR="), gen(5, "0-9"), lit(":A"), gen(34, "0-9A-Z_a-z"), lit("\"")}},
	{"travisci-access-token", []part{lit("TRAVIS="), gen(22, "0-9A-Za-z"), lit("\"")}},
	{"twilio-api-key", []part{lit("SK"), gen(32, "0-9A-Fa-f")}},
	{"twitch-api-token", []part{lit("TWITCH="), gen(30, "0-9A-Za-z"), lit("\"")}},
	{"twitter-access-secret", []part{lit("TWITTER="), gen(45, "0-9A-Za-z"), lit("\"")}},
	{"twitter-access-token", []part{lit("TWITTER="), gen(20, "0-9"), lit("-"), gen(20, "0-9A-Za-z"), lit("\"")}},
	{"twitter-api-key", []part{lit("TWITTER="), gen(25, "0-9A-Za-z"), lit("\"")}},
	{"twitter-api-secret", []part{lit("TWITTER="), gen(50, "0-9A-Za-z"), lit("\"")}},
	{"twitter-bearer-token", []part{lit("TWITTER=AAAAAAAAAAAAAAAAAAAAAA"), gen(80, "%0-9A-Za-z"), lit("\"")}},
	{"typeform-api-token", []part{lit("TYPEFORM=TFP_"), gen(59, ".0-9=A-Z_a-z"), lit("\"")}},
	{"vault-batch-token", []part{lit("hvb."), gen(138, "0-9A-Z_a-z"), lit("\"")}},
	{"vault-service-token", []part{lit("hvs."), gen(90, "0-9A-Z_a-z"), lit("\"")}},
	{"yandex-access-token", []part{lit("YANDEX=T1."), gen(20, "0-9A-Z_a-z"), lit("."), gen(86, "0-9A-Z_a-z"), lit("\"")}},
	{"yandex-api-key", []part{lit("YANDEX=AQVN"), gen(35, "0-9A-Z_a-z"), lit("\"")}},
	{"yandex-aws-access-token", []part{lit("YANDEX=YC"), gen(38, "0-9A-Z_a-z"), lit("\"")}},
	{"zendesk-secret-key", []part{lit("ZENDESK="), gen(40, "0-9A-Za-z"), lit("\"")}},
	{"generic-api-key", []part{lit("ACCESS="), gen(20, ".0-9=A-Z_a-z"), lit("\"")}},
}
