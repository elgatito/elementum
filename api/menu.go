package api

import (
	"slices"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/xbmc"
)

var (
	// MovieMenu represents Custom Movie menu
	MovieMenu = Menu{Name: "MovieMenu"}

	// TVMenu represents Custom TV menu
	TVMenu = Menu{Name: "TVMenu"}
)

// Menu is the lists the user added to the menu of movies or shows.
type Menu struct {
	Name     string      `json:"name"`
	AddItems []*MenuItem `json:"add_items"`

	mu sync.Mutex
}

// MenuItem ...
type MenuItem struct {
	Link string `json:"link"`
	Name string `json:"name"`
}

// Load ...
func (m *Menu) Load() {
	m.mu.Lock()
	defer m.mu.Unlock()
	database.GetCache().GetObject(database.CommonBucket, m.Name, m)
}

// Items returns the lists of the menu. An edit replaces the slice and does not change it.
func (m *Menu) Items() []*MenuItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.AddItems
}

// Contains tells whether a list is in the menu.
func (m *Menu) Contains(link string) bool {
	return slices.ContainsFunc(m.Items(), hasLink(link))
}

// Add puts a list into the menu, once.
func (m *Menu) Add(i *MenuItem) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.ContainsFunc(m.AddItems, hasLink(i.Link)) {
		m.AddItems = append(slices.Clone(m.AddItems), i)
		database.GetCache().SetObject(database.CommonBucket, m.Name, m)
	}
}

// Remove takes a list out of the menu.
func (m *Menu) Remove(i *MenuItem) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if slices.ContainsFunc(m.AddItems, hasLink(i.Link)) {
		m.AddItems = slices.DeleteFunc(slices.Clone(m.AddItems), hasLink(i.Link))
		database.GetCache().SetObject(database.CommonBucket, m.Name, m)
	}
}

func hasLink(link string) func(*MenuItem) bool {
	return func(i *MenuItem) bool { return i.Link == link }
}

// MenuAdd ...
func MenuAdd(ctx *gin.Context) { editMenu(ctx, (*Menu).Add) }

// MenuRemove ...
func MenuRemove(ctx *gin.Context) { editMenu(ctx, (*Menu).Remove) }

func editMenu(ctx *gin.Context, edit func(*Menu, *MenuItem)) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	menu := &TVMenu
	if ctx.Params.ByName("type") == "movie" {
		menu = &MovieMenu
	}
	edit(menu, &MenuItem{Name: ctx.Query("name"), Link: ctx.Query("link")})

	ctx.String(200, "")
	xbmcHost.Refresh()
}
