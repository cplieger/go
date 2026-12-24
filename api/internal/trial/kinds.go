package trial

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	Force   bool   `json:"force"`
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
		{Name: "titles.poster", Method: "GET", Path: "/api/titles/{id}/poster", Needs: "titles.read", About: "The poster, also in parts.", Types: []string{"image/png"}, Handle: api.Do(a.poster)},
		{Name: "titles.export", Method: "GET", Path: "/api/export", Needs: "titles.read", About: "All titles as a table to save.", Types: []string{"text/csv"}, Handle: api.Do(a.export)},
		{Name: "titles.set_poster", Method: "PUT", Path: "/api/titles/{id}/poster", Needs: "titles.edit", About: "Stores a poster.", MaxBody: 1 << 20, Handle: api.Do(a.setPoster)},
		{Name: "notes.follow", Method: "GET", Path: "/api/titles/{id}/notes", Needs: "titles.read", About: "Notes as they are written.", Handle: api.Do(a.follow)},
		{Name: "shell.open", Method: "GET", Path: "/api/shell", Needs: "jobs.start", About: "A two-way connection that repeats what you say.", Handle: api.Do(a.shell)},
		{Name: "visit.back", Method: "GET", Path: "/api/back", Needs: api.Public, About: "Where another service sends the browser back to.", Handle: api.Do(a.back)},
		{Name: "shelf.list", Method: "GET", Path: "/api/shelf", Needs: "titles.read", About: "A list with a value beside it.", Codes: []api.Code{ShelfLocked}, Handle: api.Do(a.shelf)},
		{Name: "orders.place", Method: "POST", Path: "/api/orders", Needs: "jobs.start", About: "Buys something. Safe to repeat.", Status: 201, Handle: api.Do(a.order)},
		{Name: "secrets.save", Method: "PUT", Path: "/api/secret", Needs: "titles.edit", MayNeed: []string{"people.manage"}, About: "Saves an address; sending the secret elsewhere needs people.manage.", Handle: api.Do(a.secret)},
	}
}

func (a *App) poster(_ context.Context, in titleRef) (api.File, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if in.ID == 999 {
		return api.File{}, api.Refuse(NoTitleInFile, "")
	}
	if a.Poster == nil {
		a.Poster = bytes.Repeat([]byte("0123456789"), 100)
	}
	return api.File{Content: bytes.NewReader(a.Poster), Tag: strconv.Itoa(len(a.Poster))}, nil
}

// NoTitleInFile is not named by its call on purpose: the caller must get an
// internal error, never a refusal the description does not know.
var NoTitleInFile = api.Code{Name: "not_named", Status: 404, About: "Not in the description."}

func (a *App) export(ctx context.Context, _ none) (api.File, error) {
	r, w := io.Pipe()
	go func() {
		for i := 1; i <= 3; i++ {
			fmt.Fprintf(w, "%d;Title %d\n", i, i)
			if a.ExportHangs {
				<-ctx.Done()
			}
		}
		w.CloseWithError(ctx.Err())
	}()
	return api.File{Content: r, Name: "Titel für alle.csv"}, nil
}

func (a *App) setPoster(_ context.Context, in pictureOf) (Stored, error) {
	b, err := io.ReadAll(in.Body)
	if err != nil {
		return Stored{}, fmt.Errorf("storing: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.Poster = b
	return Stored{Bytes: int64(len(b)), Type: in.Body.Type}, nil
}

// follow sends what came after the caller's last note, then one every 50 ms.
func (a *App) follow(_ context.Context, in notesAfter) (api.Stream[Note], error) {
	n, _ := strconv.Atoi(string(in.After))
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

func (a *App) shell(context.Context, none) (api.Socket, error) {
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

func (a *App) back(ctx context.Context, _ none) (api.Redirect, error) {
	seen := "nobody"
	if c, err := api.Request(ctx).Cookie("seen"); err == nil {
		seen = c.Value
	}
	if err := api.SetCookie(ctx, &http.Cookie{Name: "seen", Value: "again", Path: "/", HttpOnly: true, Secure: true}); err != nil {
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

func (a *App) secret(ctx context.Context, in secretOf) (api.None, error) {
	if strings.Contains(in.Body.Address, "elsewhere") {
		if err := api.May(ctx, "people.manage"); err != nil {
			return api.None{}, err
		}
	}
	return api.None{}, nil
}
