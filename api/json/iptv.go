package jsonapi

import (
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/iptv"
)

func iptvSource(p iptv.Source) IptvSource {
	kind := IptvSourceTypePlaylist
	if p.Guide {
		kind = IptvSourceTypeGuide
	}
	return IptvSource{
		Id: p.ID, Type: kind, Name: p.Name, Host: p.Host(), Updates: p.Address != "", UpdatedAt: p.Updated,
		Error: p.Error, Channels: p.Count(),
	}
}

// ListIptvSources lists the user's playlists and TV guides.
func (Server) ListIptvSources(c *gin.Context) {
	out := []IptvSource{}
	for _, p := range iptv.Sources() {
		out = append(out, iptvSource(p))
	}
	c.JSON(http.StatusOK, out)
}

// AddIptvSource reads a playlist or a TV guide and stores it.
func (Server) AddIptvSource(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2*iptv.MaxSize) // JSON escapes make the text longer
	b := body[IptvSourceNew](c)
	if b == nil {
		return
	}
	if f := checkParams(nil, nil, b.Type); f != nil {
		fail(c, f)
		return
	}
	address, content := strings.TrimSpace(derefOr(b.Address)), derefOr(b.Content)
	switch {
	case (address == "") == (content == ""):
		fail(c, bad("give either address or content"))
		return
	case address != "" && !strings.Contains(address, "://") && !filepath.IsAbs(address):
		fail(c, bad("address must be an http(s) address or the full path of a file"))
		return
	}
	p, err := iptv.Add(c.Request.Context(), iptv.Source{Guide: b.Type == IptvSourceTypeGuide, Name: strings.TrimSpace(derefOr(b.Name)), Address: address}, content)
	if err != nil {
		fail(c, bad(err.Error()))
		return
	}
	c.JSON(http.StatusCreated, iptvSource(p))
}

// RemoveIptvSource deletes a playlist or a TV guide.
func (Server) RemoveIptvSource(c *gin.Context, id string) {
	if err := iptv.Remove(id); err != nil {
		failIptv(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// RefreshIptvSource reads a playlist or a TV guide again now.
func (Server) RefreshIptvSource(c *gin.Context, id string) {
	p, err := iptv.Refresh(c.Request.Context(), id)
	if err != nil {
		failIptv(c, err)
		return
	}
	c.JSON(http.StatusOK, iptvSource(p))
}

func failIptv(c *gin.Context, err error) {
	if errors.Is(err, iptv.ErrNotFound) {
		fail(c, failed(http.StatusNotFound, ErrorCodeNotFound, err.Error()))
		return
	}
	log.Errorf("IPTV playlist: %s", err)
	fail(c, failed(http.StatusInternalServerError, ErrorCodeInternalError, "the playlists could not be saved"))
}

// ListIptvGroups lists the groups of channels.
func (Server) ListIptvGroups(c *gin.Context, p ListIptvGroupsParams) {
	out := []IptvGroup{}
	for _, g := range iptv.Groups(derefOr(p.Playlist)) {
		out = append(out, IptvGroup{Name: g.Name, Count: g.Count})
	}
	c.JSON(http.StatusOK, out)
}

// ListIptvChannels lists channels with links to their streams.
func (Server) ListIptvChannels(c *gin.Context, p ListIptvChannelsParams) {
	if f := checkParams(p.Page, p.Limit, p.Sort); f != nil {
		fail(c, f)
		return
	}
	page, limit := 1, 20
	if p.Page != nil {
		page = *p.Page
	}
	if p.Limit != nil {
		limit = *p.Limit
	}
	from := time.Now()
	if p.From != nil {
		from = time.Unix(*p.From, 0)
	}
	hours := derefOr(p.Hours)
	if hours < 0 || hours > 24 {
		fail(c, bad("hours must be between 0 and 24"))
		return
	}
	all := iptv.Channels(derefOr(p.Playlist), p.Group, derefOr(p.Sort) == ListIptvChannelsParamsSortName)
	out := IptvChannelPage{Items: []IptvChannel{}, Page: page, Limit: limit, TotalPages: (len(all) + limit - 1) / limit, TotalResults: len(all)}
	if page <= out.TotalPages { // also keeps the product below from overflowing
		start := (page - 1) * limit
		channels := all[start:min(start+limit, len(all))]
		schedules := iptv.Schedules(iptv.Sources(), channels, from, from.Add(time.Duration(hours)*time.Hour))
		for i, ch := range channels {
			programmes := []IptvProgramme{}
			for _, x := range schedules[i] {
				programmes = append(programmes, IptvProgramme{Start: x.Start.Unix(), Stop: x.Stop.Unix(), Title: x.Title, Text: x.Text})
			}
			out.Items = append(out.Items, IptvChannel{
				Number: ch.Number, Name: ch.Name, Logo: ch.Logo, Groups: append([]string{}, ch.Groups...),
				Programmes: programmes,
				StreamUrl:  "/api/iptv/stream/" + ch.Stream.Link(),
			})
		}
	}
	c.JSON(http.StatusOK, out)
}

// GetIptvStream relays a channel, or a part of one.
func (Server) GetIptvStream(c *gin.Context, token string, _ string) {
	if !iptv.Relay(c.Writer, c.Request, token) {
		fail(c, forbidden)
	}
}
