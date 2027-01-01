package api

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/anacrolix/missinggo/perf"
	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/xbmc"
)

const providerPrefix = "plugin://plugin.video.elementum/provider/"

// Addon ...
type Addon struct {
	ID      string
	Name    string
	Version string
	Enabled bool
	Status  int
}

// providerAddons returns the provider add-ons of Kodi, the enabled ones first.
func providerAddons(xbmcHost *xbmc.XBMCHost) []Addon {
	defer perf.ScopeTimer()()

	list := make([]Addon, 0)
	for _, addon := range xbmcHost.GetAddons("xbmc.python.script", "executable", "all", []string{"name", "version", "enabled"}).Addons {
		if strings.HasPrefix(addon.ID, "script.elementum.") {
			list = append(list, Addon{ID: addon.ID, Name: addon.Name, Version: addon.Version, Enabled: addon.Enabled})
		}
	}
	sortAddons(list)
	return list
}

// sortAddons puts the enabled ones first, and those without failures before the others.
func sortAddons(list []Addon) {
	slices.SortStableFunc(list, func(a, b Addon) int {
		if a.Enabled != b.Enabled {
			if a.Enabled {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Status, b.Status)
	})
}

// getProviders is providerAddons with the status of each, which is a question to Kodi.
func getProviders(xbmcHost *xbmc.XBMCHost) []Addon {
	list := providerAddons(xbmcHost)
	var wg sync.WaitGroup
	for i := range list {
		wg.Go(func() { list[i].Status = xbmcHost.AddonCheck(list[i].ID) })
	}
	wg.Wait()
	sortAddons(list)
	return list
}

// ProviderList ...
func ProviderList(ctx *gin.Context) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	providers := getProviders(xbmcHost)

	items := make(xbmc.ListItems, 0, len(providers))
	for _, provider := range providers {
		status := "[COLOR FF009900]OK[/COLOR]"
		if provider.Status > 0 {
			status = "[COLOR FF999900]FAILED[/COLOR]"
		}

		enabled := "[COLOR FF009900]Enabled[/COLOR]"
		if !provider.Enabled {
			enabled = "[COLOR FF990000]Disabled[/COLOR]"
		}

		item := &xbmc.ListItem{
			Label:      fmt.Sprintf("%s - %s - %s %s", status, enabled, provider.Name, provider.Version),
			Path:       URLForXBMC("/provider/%s/settings", provider.ID),
			IsPlayable: false,
		}
		item.ContextMenu = [][]string{runPlugin("30242", "/provider/%s/check", provider.ID)}
		if provider.Enabled {
			item.ContextMenu = append(item.ContextMenu,
				runPlugin("30241", "/provider/%s/disable", provider.ID),
				runPlugin("30244", "/provider/%s/settings", provider.ID),
			)
		} else {
			item.ContextMenu = append(item.ContextMenu, runPlugin("30240", "/provider/%s/enable", provider.ID))
		}
		item.ContextMenu = append(item.ContextMenu, runPlugin("30274", "/providers/enable"), runPlugin("30275", "/providers/disable"))
		items = append(items, item)
	}

	ctx.JSON(200, xbmc.NewViewFor(ctx, "", items))
}

// ProviderSettings ...
func ProviderSettings(ctx *gin.Context) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	addonID := ctx.Params.ByName("provider")
	xbmcHost.AddonSettings(addonID)
	ctx.String(200, "")
}

// ProviderCheck ...
func ProviderCheck(ctx *gin.Context) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	addonID := ctx.Params.ByName("provider")
	failures := xbmcHost.AddonCheck(addonID)
	translated := ui.Translate(ui.LanguageOf(xbmcHost), "LOCALIZE[30243]")
	ui.ToastOn(ui.For(xbmcHost), fmt.Sprintf("%s: %d", translated, failures))
	ctx.String(200, "")
}

// ProviderFailure ...
func ProviderFailure(ctx *gin.Context) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	addonID := ctx.Params.ByName("provider")
	xbmcHost.AddonFailure(addonID)
	ctx.String(200, "")
}

// ProviderSwitch enables or disables a provider add-on.
func ProviderSwitch(enabled bool) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost != nil {
			switchProviders(ctx, xbmcHost, enabled, Addon{ID: ctx.Params.ByName("provider")})
		}
	}
}

// ProviderSwitchAll enables or disables all provider add-ons.
func ProviderSwitchAll(enabled bool) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost != nil {
			switchProviders(ctx, xbmcHost, enabled, providerAddons(xbmcHost)...)
		}
	}
}

func switchProviders(ctx *gin.Context, xbmcHost *xbmc.XBMCHost, enabled bool, addons ...Addon) {
	for _, addon := range addons {
		xbmcHost.SetAddonEnabled(addon.ID, enabled)
	}
	if xbmcHost.InfoLabel("Container.FolderPath") == providerPrefix {
		xbmcHost.Refresh()
	}
	ctx.String(200, "")
}
