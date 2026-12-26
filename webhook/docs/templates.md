# Template files

A template file describes one service. This page is for whoever adds a service to an app, or changes one. You need no Go code and no new version of the app.

Put the file into the app's template folder. The app's own manual names the folder. The file's name is the template's ID: up to 64 lowercase letters, digits and hyphens, then `.json`. A file with the name of a template that comes with the app replaces it. If your file is broken, neither of the two is used, so nothing is sent in a form you did not mean. For the same reason there are no templates at all while the app cannot read the folder, or while the folder holds more than 100 files.

## Example

```json
{
  "version": 1,
  "name": "My chat",
  "help": "In My chat: Settings, Integrations, New webhook.",
  "link": "https://example.com/docs/webhooks",
  "markup": "markdown",
  "fields": [
    {"id": "address", "kind": "address", "name": "Webhook URL", "needed": true},
    {"id": "title", "kind": "line", "name": "Title", "value": "{{title}}"},
    {"id": "content", "kind": "text", "name": "Content", "value": "{{text}}\n{{details}}"}
  ],
  "levels": {
    "color": {"critical": 15548997, "important": 16705372, "info": 5793266, "over": 5763719}
  },
  "request": {
    "address": "{{my.address}}",
    "body": {
      "text": "**{{my.title}}**\n{{my.content}}\n{{link}}",
      "color": "{{level.color}}"
    },
    "limits": {"/text": {"characters": 4000}}
  }
}
```

## The parts

| Key | Meaning |
| --- | --- |
| `version` | Always `1` |
| `name` | What the list of services shows |
| `help`, `link` | Where a person finds the address or the key. `link` is an `https` address |
| `markup` | How the service reads a text: `none` (the default), `markdown` or `slack` |
| `fields` | What a person fills in, in this order, at most 20 |
| `levels` | Under a name of your choice four values, for `info`, `important`, `critical` and `over`. Each is a text or a number, such as a color. `over` is for a message that says a problem has ended |
| `request` | What is sent |
| `open` | `true` shows every part of the request as a field from the start, as `generic.json` does |

### Fields

| Key | Meaning |
| --- | --- |
| `id` | A lowercase letter, then lowercase letters, digits and underscores, at most 40. Not `method`, `query`, `headers`, `format` or `data`. Never change it later, because stored values are kept under it |
| `kind` | `line`, `text`, `number`, `address`, `secret` or `choice` |
| `name`, `help`, `example` | Words for the page |
| `value` | What the field holds until somebody types something else. A `choice` needs one of its choices here |
| `needed` | `true` refuses an empty field |
| `choices` | The values of a `choice`. Each is a text, or an object with `value` and `name` |

What a person types into an `address` or a `secret` is never shown again.

### Request

| Key | Meaning |
| --- | --- |
| `method` | `POST` (the default), `PUT` or `GET`. A `GET` has no body, and the file needs none |
| `address` | A fixed `https` address, or `{{my.<id>}}` of an `address` field. Both can go on with a path, such as `{{my.address}}/message` |
| `query` | Names and values added to the address. A value replaces one of the same name. A name cannot hold a colon |
| `headers` | Names and values. The app sets `Host`, `Content-Length` and similar headers itself. A query, the headers and a form hold at most 20 each |
| `format` | `json` (the default), `form`, `xml` or `text` |
| `body` | At most 64 KiB once it is filled. For `json` any JSON value. For `xml` and `text` one text. For `form` one text with a `name=value` in each line |
| `limits` | How long a place in the body may be, in `characters` or in `bytes`. The place is a JSON pointer into the body of your file, such as `/embeds/0/description`. For `form` it is `/` and the name, and for `text` it is empty. `xml` has no limits |

A person can choose to see everything. Then the method, the query, the headers, the format and the body are fields as well, and hold what your file says until somebody changes them.

## Names in braces

| Name | Stands for |
| --- | --- |
| `{{title}}`, `{{text}}` | The words of the message |
| `{{app}}`, `{{kind}}`, `{{id}}` | The app, the kind of message, and an ID that is the same for each try |
| `{{level}}` | `info`, `important` or `critical` |
| `{{state}}` | `new`, or `over` when a problem has ended |
| `{{link}}`, `{{time}}` | A whole address, and the time in UTC |
| `{{details}}` | Facts, one `name: value` in each line |
| `{{my.<id>}}` | A field |
| `{{level.<name>}}` | An entry of `levels` |

One text holds at most 50 names. A field can hold the names of the message. A part of the request can hold the names of fields too, but not of an `address`. Any other name is refused, so a typing mistake is found when the file is read.

## How the request is made

1. The names are filled into the JSON, form or XML after it is read. You never escape anything, and no word can break the request.
2. A value that is only one name keeps its type. A `number` field is sent as a number, and an entry of `levels` as it stands.
3. A value whose names are all empty is left out, with the words your file has around them. So is a header, and a line in a longer text: `See {{link}}` is gone when there is no link. What a person typed into a field stays, and so does a value you wrote as `""`.
4. A place that is longer than its limit is shortened in the longest words of the message, with `…` at the end. What a person typed is shortened last. A link is never shortened: when it takes more than half of a place that is too long, it is left out. A secret that does not fit is refused.
5. Characters are counted as UTF-16 units, the strictest way in use.
6. Spaces at the start and the end of a query value, a header and a form value are dropped.
7. In what a message brings, the signs your `markup` reads lose their force. What a person types into a field keeps them. Write `{{app:plain}}` at a place the service does not read that way, such as the footer of a Discord box.
