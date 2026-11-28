package main

import (
	"fmt"
	"strings"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"
)

// The main window's size as it first opens, and its sidebar's, which shows the panel's list at the panel's fixed width.
const (
	windowWidth  = 1200
	windowHeight = 760
	sidebarWidth = panelWidth
)

// The main window's card: its margin from the window's edges and the title bar, and its corners.
const (
	cardInset  = 6
	cardRadius = 10
)

// windowRoot is the main window: a title bar of the panel's tools, the app's name at its center, over a card of the panel's list in a sidebar beside the page of the website chosen there, wider. Both follow the same state, so a website chosen here is the panel's too.
func (a *app) windowRoot(cx *core.Scope) core.Node {
	a.bindKeys(cx)
	if desktop.IsAvailable(cx) {
		desktop.SetTitleBar(cx, desktop.TitleBarHidden, ui.HeaderHeight)
	}
	colors := ui.ColorsOf(cx)
	return core.View{TestID: "window", Style: ui.FillRest, StyleFunc: func() core.Style {
		return core.Style{Background: ui.Chrome(cx), Color: colors.Text()}
	}, Children: []core.Node{a.windowBar(cx), a.windowCard(cx)}}
}

// windowBar is the title bar, which drags the window: the range after the window's controls, the app's name at the center, and the panel's tools at the end.
func (a *app) windowBar(cx *core.Scope) core.Node {
	name := oneLine(ui.Text(msgsOf(cx).AppName(), 13, ui.Semibold, ui.ColorsOf(cx).Text))
	name.Role, name.TestID = core.RoleHeader, "window-name"
	title := core.View{Style: core.Style{Position: core.Absolute, Top: core.Pt(0), Bottom: core.Pt(0), Left: core.Pt(0), Right: core.Pt(0),
		AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter, PointerEvents: core.PointerEventsNone},
		Children: []core.Node{name}}
	return core.View{TestID: "window-header", Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOn},
		StyleFunc: func() core.Style {
			safe := core.Insets(cx)
			bar := desktop.TitleBar(cx)
			return core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 4, FlexShrink: 0,
				Height:  core.Pt(ui.ShellHeaderHeight(cx) + safe.Top),
				Padding: core.Edges{Top: safe.Top, Left: gutter + bar.Left + safe.Left, Right: gutter + bar.Right + safe.Right}}
		},
		Children: []core.Node{
			title,
			a.region(a.windowRangeKey, a.windowRange),
			ui.Spacer{},
			a.region(a.windowRangeKey, a.windowActions),
		}}
}

// windowCard floats the sidebar and the page on the window's chrome, as a rounded card with an edge and a shadow.
func (a *app) windowCard(cx *core.Scope) core.Node {
	colors := ui.ColorsOf(cx)
	content := core.View{Style: ui.FillRest.Merge(core.Style{Direction: core.Row, CornerRadius: cardRadius, Overflow: core.Hidden}),
		Children: []core.Node{
			a.region(a.sidebarKey, a.windowSidebar),
			core.View{Style: core.Style{FlexGrow: 1, FlexShrink: 1, MinWidth: core.Pt(0)},
				Children: []core.Node{a.region(a.pageKey, a.windowContent)}},
		}}
	return core.View{TestID: "window-card", Style: ui.FillRest.Merge(core.Style{CornerRadius: cardRadius,
		Margin: core.Edges{Left: cardInset, Right: cardInset, Bottom: cardInset}}),
		StyleFunc: func() core.Style {
			return core.Style{Background: ui.Alpha(colors.Background(), 0.9), OutlineWidth: 1, OutlineColor: colors.Line(),
				Shadows: []core.BoxShadow{ui.Shadow(0, 1, 2, 0, ui.Black(0.05)), ui.Shadow(0, 4, 16, 0, ui.Black(0.07))}}
		},
		Children: []core.Node{content}}
}

// sidebarKey changes as what the sidebar shows does: the list as the panel shows it, the website open, and each website's name and domain.
func (a *app) sidebarKey() string {
	var b strings.Builder
	fmt.Fprint(&b, a.page, a.open, a.configured(), a.listContentKey(), ";")
	for _, s := range a.ordered() {
		fmt.Fprintf(&b, "%s:%s:%s;", s.ID, s.Name, s.Domain)
	}
	return b.String()
}

// windowSidebar is the panel's list at the panel's width: the totals, then every website with its trend and counts, the one open selected.
func (a *app) windowSidebar(cx *core.Scope) core.Node {
	if !a.configured() {
		return core.Group(nil)
	}
	colors := ui.ColorsOf(cx)
	var list core.Node
	if len(a.sites) == 0 {
		list = core.View{Style: core.Style{FlexGrow: 1, Padding: core.All(gutter - inset)}, Children: []core.Node{a.list(cx)}}
	} else {
		rows := []core.Node{a.summary(cx), a.listHeading(cx)}
		for _, s := range a.ordered() {
			rows = append(rows, a.sidebarSite(cx, s))
		}
		list = ui.ScrollView{Style: ui.FillRest, TestID: "window-sites", EdgeColor: edgeColor(cx),
			ContentStyle: core.Style{Gap: 1, Padding: core.All(gutter - inset)}, Children: rows}
	}
	return core.View{Style: core.Style{Width: core.Pt(sidebarWidth), MinWidth: core.Pt(sidebarWidth), FlexShrink: 0, Borders: core.Edges{Right: 1}},
		StyleFunc: func() core.Style { return core.Style{BorderColor: colors.Line()} },
		Children:  []core.Node{list}}
}

func (a *app) sidebarSite(cx *core.Scope, s *site) core.Node {
	id := s.ID
	row := a.siteRow(cx, s, "window-site-"+id, func() bool { return a.page == pageSite && a.open == id })
	row.Style = row.Style.Merge(core.Style{FlexShrink: 0, MinWidth: core.Pt(0), Cursor: core.CursorDefault})
	return ui.ContextMenu{Trigger: row, Children: a.siteMenu(cx, s), TestID: "window-site-menu-" + id}
}

// siteMenu is what a secondary click on a website in the sidebar offers: its settings, the website itself, its Umami page when the server has one, and deleting it.
func (a *app) siteMenu(cx *core.Scope, s *site) []core.Node {
	tr := msgsOf(cx)
	id, domain := s.ID, s.Domain
	items := []core.Node{
		ui.MenuItem{Text: tr.WebsiteSettings(), Icon: lucide.SlidersHorizontal, OnSelect: func() { a.manageSite(id) }},
	}
	if domain != "" {
		items = append(items, ui.MenuItem{Text: tr.OpenWebsite(), Icon: lucide.Globe, OnSelect: func() { cx.OpenURL("https://"+domain, nil) }})
	}
	if u := a.dashboardOf(s.website); u != "" {
		items = append(items, ui.MenuItem{Text: tr.OpenUmami(), Icon: lucide.ExternalLink, OnSelect: func() { cx.OpenURL(u, nil) }})
	}
	return append(items, ui.MenuSeparator{},
		ui.MenuItem{Text: tr.DeleteWebsite(), Icon: lucide.Trash, Variant: ui.MenuItemDanger,
			Disabled: live(a, func() bool { return a.deleting }), OnSelect: func() { a.confirmDeleteSite(cx, id) }})
}

// showOverview shows the list alone: the panel's, and in the window the sidebar beside no website's page.
func (a *app) showOverview() {
	if a.page == pageSettings || a.page == pageAccount {
		a.resetSettings()
	}
	a.page, a.selected, a.copied = pageSites, -1, ""
	a.invalidate()
}

func (a *app) windowRangeKey() string { return fmt.Sprint(a.configured()) }

// windowRange is the range the sidebar's list and the website's page show, at the start of the title bar as in the panel's bar.
func (a *app) windowRange(cx *core.Scope) core.Node {
	if !a.configured() {
		return core.Group(nil)
	}
	return row(0, a.rangeControl(cx))
}

// windowActions are the panel's tools at the end of the title bar: adding a website, refresh and settings.
func (a *app) windowActions(cx *core.Scope) core.Node {
	if !a.configured() {
		return core.Group(nil)
	}
	tr := msgsOf(cx)
	return row(4,
		a.toolButton(cx, lucide.Plus, tr.AddWebsite(), nil, a.startAdd, "window-add"),
		a.refreshButton(cx),
		a.toolButton(cx, lucide.Settings, tr.Settings(), nil, a.showSettings, "window-settings"),
	)
}

// windowContent is the page the panel would show, without the panel's own bars, and a site's page laid out wide.
func (a *app) windowContent(cx *core.Scope) core.Node {
	switch {
	case !a.configured() || a.page == pageSettings:
		return formColumn(a.settingsContent(cx))
	case a.page == pageAccount:
		return formColumn(a.accountContent(cx))
	case a.page == pageAdd:
		return formColumn(a.addContent(cx))
	case a.page == pageManage:
		return formColumn(a.manageContent(cx))
	case a.page == pageSite && a.site(a.open) != nil:
		return a.region(a.detailKey, func(cx *core.Scope) core.Node { return a.detailView(cx, a.site(a.open), true) })
	}
	return a.chooseWebsite(cx)
}

// chooseWebsite fills the window's page while no website's is open.
func (a *app) chooseWebsite(cx *core.Scope) core.Node {
	colors := ui.ColorsOf(cx)
	return core.View{Style: core.Style{FlexGrow: 1, AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter, Gap: 10, Padding: core.All(24)},
		TestID: "choose-website",
		Children: []core.Node{
			ui.Icon(lucide.MousePointerClick, 28, colors.Faint),
			core.Text{Content: msgsOf(cx).ChooseWebsite(), Style: core.Style{FontSize: 13, TextAlign: core.TextAlignCenter},
				StyleFunc: ui.Colored(colors.Muted)},
		}}
}

// formMaxWidth keeps a form's labels near their values in a wide window.
const formMaxWidth = 680

// formColumn centers a form page in the window at a width it reads well at.
func formColumn(page core.Node) core.Node {
	return core.View{Style: ui.FillRest.Merge(core.Style{AlignItems: core.AlignCenter}), Children: []core.Node{
		core.View{Style: core.Style{FlexGrow: 1, Width: core.Pct(100), MaxWidth: core.Pt(formMaxWidth), MinHeight: core.Pt(0)}, Children: []core.Node{page}},
	}}
}
