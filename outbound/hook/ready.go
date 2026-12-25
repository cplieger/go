package hook

// ReadyWay is a text for one service, to begin with: a person picks it, fills
// in what is missing, and can change all of it.
type ReadyWay struct {
	Name   string `json:"name"`
	Where  string `json:"where"` // where the address and the key come from
	Header string `json:"header"`
	Body   string `json:"body"`
}

// Ready lists them. The form of each was read in the service's own
// documentation in December 2026. CHANGE-ME is what only the person knows.
func Ready() []ReadyWay {
	return []ReadyWay{
		{
			"Discord", "Server Settings, Integrations, Webhooks: copy the whole address; the key is in it. With ?wait=true at its end Discord says when it did not keep a message.", "",
			`{"content": "**{title}**\n{text}\n{link}", "allowed_mentions": {"parse": []}}`,
		}, {
			"Slack", "An app with Incoming Webhooks switched on: copy the whole address; the key is in it.", "",
			`{"text": "*{title}*\n{text}\n{link}"}`,
		}, {
			"Mattermost", "Integrations, Incoming Webhooks: copy the whole address; the key is in it.", "",
			`{"text": "**{title}**\n{text}\n{link}"}`,
		}, {
			"ntfy", "The address of the server alone, such as https://ntfy.sh; the topic goes into the text, an access token is the key. Take the header out when the topic is open.",
			"Authorization: Bearer {key}",
			`{"topic": "CHANGE-ME", "title": "{title}", "message": "{text}", "priority": "{priority}", "click": "{link}"}`,
		}, {
			"Gotify", "The address of the server with /message at its end; the key is the token of an application.", "X-Gotify-Key: {key}",
			`{"title": "{title}", "message": "{text}\n{link}", "priority": "{priority}"}`,
		}, {
			"Telegram", "https://api.telegram.org/bot{key}/sendMessage, with the token of your bot as the key; the number of the chat goes into the text.", "",
			`{"chat_id": "CHANGE-ME", "text": "{title}\n{text}\n{link}"}`,
		}, {
			"Pushover", "https://api.pushover.net/1/messages.json; the key is the token of an application, your user key goes into the text.", "",
			`{"token": "{key}", "user": "CHANGE-ME", "title": "{title}", "message": "{text}", "url": "{link}"}`,
		}, {
			"Apprise, for mail, Matrix, Signal and many others", "The address of your Apprise API with /notify/ and the name of your configuration.", "",
			`{"title": "{title}", "body": "{text}\n{link}"}`,
		}, {
			"Home Assistant, or a program of your own", "In Home Assistant: a trigger Webhook in an automation; copy its address.", "",
			`{"app": "{app}", "kind": "{kind}", "state": "{state}", "level": "{level}", "title": "{title}", "text": "{text}", "link": "{link}", "time": "{time}", "values": "{values}"}`,
		},
	}
}
