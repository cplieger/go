package trial

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/api"
)

// The calls that answer something else than JSON, or need more than one
// permission.

// Note is one line of a title's notes.
type Note struct {
	Line string `json:"line"`
}

// Shelf is a list with something of its own beside it.
type Shelf struct {
	api.List[Title]
	// Room says how many more fit.
	Room int `json:"room"`
}

// Stored says how much arrived.
type Stored struct {
	Bytes int64  `json:"bytes"`
	Type  string `json:"type"`
}

type (
	notesAfter struct {
		ID    int `path:"id" min:"1"`
		After api.After
	}
	pictureOf struct {
		ID   int        `path:"id" min:"1"`
		Body api.Upload `types:"image/png,image/jpeg"`
	}
	shelfPage struct{ api.Page }
	secretOf  struct {
		Body SecretEdit
	}
	orderOf struct {
		Repeat api.Once
		Body   Order
	}
)

// Order is something that must not be bought twice.
type Order struct {
	What string `json:"what" min:"1" max:"100"`
}

// Placed is an order that stands.
type Placed struct {
	Number int `json:"number"`
}

// SecretEdit changes an address, and with it where a secret goes.
type SecretEdit struct {
	Address string `json:"address" max:"200"`
	// Save it although nothing answers there.
	Force bool `json:"force"`
}

// errShelf is an error of a package that knows nothing of calls.
var errShelf = errors.New("the shelf is locked")

// ShelfLocked is what a caller gets for it.
var ShelfLocked = api.Code{Name: "shelf_locked", Status: 409, About: "Somebody sorts the shelf."}

func translate(err error) *api.Error {
	if errors.Is(err, errShelf) {
		return api.Refuse(ShelfLocked, "")
	}
	return nil
}

func (a *App) kinds() []api.Call {
	return []api.Call{
		{Name: "titles.poster", Method: http.MethodGet, Path: "/api/titles/{id}/poster", Needs: readTitles, About: "The poster, also in parts.", Codes: []api.Code{NoTitle}, Types: []string{"image/png"}, Handle: api.Do(a.poster)},
		{Name: "titles.export", Method: http.MethodGet, Path: "/api/export", Needs: readTitles, About: "All titles as a table to save.", Types: []string{"text/csv"}, Handle: api.Do(a.export)},
		{Name: "titles.set_poster", Method: http.MethodPut, Path: "/api/titles/{id}/poster", Needs: editTitles, About: "Stores a poster.", Codes: []api.Code{NoTitle}, MaxBody: 1 << 20, Handle: api.Do(a.setPoster)},
		{Name: "titles.tag", Method: http.MethodPost, Path: "/api/titles/tags", Needs: editTitles, About: "Puts a tag on many titles. More than 500 go in several calls.", Codes: []api.Code{NoTitle, api.Changed}, Handle: api.Do(a.tag)},
		{Name: "notes.follow", Method: http.MethodGet, Path: "/api/titles/{id}/notes", Needs: readTitles, About: "Notes as they are written.", Codes: []api.Code{NoTitle}, Handle: api.Do(a.follow)},
		{Name: "shell.open", Method: http.MethodGet, Path: "/api/shell", Needs: startJobs, About: "A two-way connection that repeats what you say.", Handle: api.Do(a.shell)},
		{Name: "visit.back", Method: http.MethodGet, Path: "/api/back", Needs: api.Public, About: "Where another service sends the browser back to.", Handle: api.Do(a.back)},
		{Name: "visit.order", Method: http.MethodGet, Path: "/api/visit/{ticket}", Needs: api.Public, About: "A page with one button that takes an order to another site.", Codes: []api.Code{NoTicket}, Handle: api.Do(a.visit)},
		{Name: "shelf.list", Method: http.MethodGet, Path: "/api/shelf", Needs: readTitles, About: "A list with a value beside it.", Codes: []api.Code{ShelfLocked}, Handle: api.Do(a.shelf)},
		{Name: "orders.place", Method: http.MethodPost, Path: "/api/orders", Needs: startJobs, About: "Buys something. Safe to repeat.", Status: 201, Handle: api.Do(a.order)},
		{Name: "secrets.save", Method: http.MethodPut, Path: "/api/secret", Needs: editTitles, MayNeed: []string{managePeople}, About: "Saves an address; sending the secret elsewhere needs people.manage.", Handle: api.Do(a.secret)},
	}
}

// Tagging says which titles get which tag.
type Tagging struct {
	IDs []int  `json:"ids" min:"1" max:"500"`
	Tag string `json:"tag" min:"1" max:"40"`
}

type tagging struct{ Body Tagging }

func (a *App) tag(ctx context.Context, in tagging) (api.Many[int], error) {
	return api.Each(ctx, in.Body.IDs, func(ctx context.Context, id int) error {
		t, err := a.get(ctx, titleRef{ID: id})
		if err != nil || slices.Contains(t.Tags, in.Body.Tag) {
			return err
		}
		edit := t.TitleEdit
		edit.Tags = append(slices.Clone(t.Tags), in.Body.Tag)
		_, err = a.save(ctx, titleSave{ID: id, Read: api.IfMatch(t.Tag()), Body: edit})
		return err
	})
}

func (a *App) poster(_ context.Context, in titleRef) (api.File, error) {
	if in.ID == 999 {
		return api.File{}, api.Refuse(NoTitleInFile, "")
	}
	if !a.Has(in.ID) {
		return api.File{}, api.Refuse(NoTitle, "")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	b := a.posters[in.ID]
	if b == nil {
		b = []byte(PNG + "01" + strings.Repeat("0123456789", 99))
	}
	return api.File{Content: bytes.NewReader(b), Tag: fmt.Sprintf("%x", sha256.Sum256(b))[:16]}, nil
}

// PNG is how every such picture begins.
const PNG = "\x89PNG\r\n\x1a\n"

// NoTitleInFile is not named by its call on purpose: the caller must get an
// internal error, never a refusal the description does not know.
var NoTitleInFile = api.Code{Name: "not_named", Status: 404, About: "Not in the description."}

func (a *App) export(ctx context.Context, _ none) (api.File, error) {
	a.mu.Lock()
	rows := []string{}
	for i := 1; a.titles[i] != nil; i++ {
		rows = append(rows, fmt.Sprintf("%d;%s\n", i, a.titles[i].Name))
	}
	a.mu.Unlock()
	r, w := io.Pipe()
	go func() {
		_, _ = io.WriteString(w, "number;name\n")
		for _, row := range rows {
			_, _ = io.WriteString(w, row)
			if a.ExportHangs {
				<-ctx.Done()
			}
		}
		w.CloseWithError(ctx.Err())
	}()
	return api.File{Content: r, Name: "Titel für alle.csv"}, nil
}

func (a *App) setPoster(_ context.Context, in pictureOf) (Stored, error) {
	if !a.Has(in.ID) {
		return Stored{}, api.Refuse(NoTitle, "")
	}
	b, err := io.ReadAll(in.Body)
	if err != nil {
		return Stored{}, fmt.Errorf("storing: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.posters[in.ID] = b
	return Stored{Bytes: int64(len(b)), Type: in.Body.Type}, nil
}

// follow sends what came after the caller's last note, then one every 50 ms.
func (a *App) follow(_ context.Context, in notesAfter) (api.Stream[Note], error) {
	if !a.Has(in.ID) {
		return nil, api.Refuse(NoTitle, "")
	}
	n, err := strconv.Atoi(cmp.Or(string(in.After), "0"))
	if err != nil {
		return nil, api.Refuse(api.InvalidNext, "")
	}
	return func(ctx context.Context, send func(string, Note) error) error {
		for {
			n++
			if err := send(strconv.Itoa(n), Note{Line: "note " + strconv.Itoa(n) + "\nof " + strconv.Itoa(in.ID)}); err != nil {
				return err
			}
			if a.NotesBreakAt == n {
				return errors.New("the notes broke off")
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	}, nil
}

func (*App) shell(context.Context, none) (api.Socket, error) {
	return func(w http.ResponseWriter, _ *http.Request) {
		conn, b, err := http.NewResponseController(w).Hijack()
		if err != nil {
			http.Error(w, "no two-way connection here", http.StatusInternalServerError)
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
		for s := bufio.NewScanner(b); s.Scan(); {
			_, _ = fmt.Fprintf(conn, "you said %s\n", s.Text())
		}
	}, nil
}

// NoTicket is what a person gets who comes too late.
var NoTicket = api.Code{Name: "no_such_ticket", Status: 404, About: "This link has ended. Ask for a new one."}

type visit struct {
	Ticket string `path:"ticket" max:"40"`
}

func (*App) visit(_ context.Context, in visit) (api.Form, error) {
	if in.Ticket != "good" {
		return api.Form{}, api.Refuse(NoTicket, "")
	}
	return api.Form{
		To: "https://shop.example/orders/new?state=good", Fields: map[string]string{"order": `{"what":"tea"}`, "from": "<Trial>"},
		Title: "Order at the shop", Text: "The shop shows you the order. When you accept it there, you come back here.", Button: "Go to the shop",
	}, nil
}

func (*App) back(ctx context.Context, in struct{ Query api.AnyQuery }) (api.Redirect, error) {
	seen := "nobody"
	if c, err := api.Request(ctx).Cookie("seen"); err == nil {
		seen = c.Value
	}
	if from := in.Query["from"]; len(from) > 1 {
		return "", api.Refuse(api.InvalidRequest, "from was sent twice.")
	} else if len(from) == 1 {
		seen = url.PathEscape(from[0])
	}
	if err := api.SetCookie(ctx, &http.Cookie{Name: "seen", Value: "again", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode}); err != nil {
		return "", err
	}
	return api.Redirect("/hello/" + seen), nil
}

func (a *App) shelf(_ context.Context, in shelfPage) (Shelf, error) {
	if a.ShelfLocked {
		return Shelf{}, fmt.Errorf("opening: %w", errShelf)
	}
	s := Shelf{Room: 7}
	if in.Position == "" {
		next := "a.b" // a position may hold a dot
		s.Next = &next
	}
	return s, nil
}

func (a *App) order(ctx context.Context, in orderOf) (Placed, error) {
	a.mu.Lock()
	a.orders++
	n := a.orders
	a.mu.Unlock()
	select {
	case <-time.After(a.OrderTakes):
	case <-ctx.Done():
		return Placed{}, ctx.Err()
	}
	switch in.Body.What {
	case "poison":
		panic("an order that breaks")
	case "gold":
		return Placed{}, errors.New("the shop is closed")
	}
	return Placed{Number: n}, nil
}

func (*App) secret(ctx context.Context, in secretOf) (api.None, error) {
	if strings.Contains(in.Body.Address, "elsewhere") {
		if err := api.May(ctx, managePeople); err != nil {
			return api.None{}, err
		}
	}
	return api.None{}, nil
}
