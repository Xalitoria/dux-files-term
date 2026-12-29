pragma ComponentBehavior: Bound

import QtQuick
import QtQuick.Shapes
import QtQuick.Window
import Quickshell
import Quickshell.Wayland
import qs.Common
import qs.Services
import qs.DCommon.Common as DC
import qs.DCommon.Widgets
import qs.DCommon.FileBrowser
import qs.Modules.Settings
import "../DCommon/Common/WindowFit.js" as WindowFit
import "../DCommon/Common/WindowLayout.js" as WindowLayout

FloatingWindow {
    id: window

    signal closeRequested(bool force)
    signal newWindowRequested(var locations)

    required property int windowId
    readonly property bool primary: WindowService.primaryId === windowId
    property var toplevel: null

    property int activePaneIndex: 0
    property bool splitView: false
    property real splitRatio: 0.5
    property string terminalMode: "hidden"
    property var activeTerminal: null
    property var ringingTabs: []
    property var terminalTransport: DuxFilesService
    property real terminalHeight: FilesMetrics.terminalDefaultHeight
    property real terminalWidthRatio: FilesMetrics.terminalDefaultWidthRatio
    property bool showHidden: SessionData.lastUsed("showHidden", SettingsData.showHidden)
    property bool previewOpen: SessionData.lastUsed("previewOpen", true)
    property bool overviewOpen: false
    property var pushedSelection: null

    readonly property string opScope: "window" + windowId
    readonly property var cutSet: {
        const set = ({});
        if (!ClipboardService.cut)
            return set;
        for (const path of ClipboardService.paths)
            set[path] = true;
        return set;
    }
    readonly property var secondPane: splitLoader.item
    readonly property var panes: [primaryPane, secondPane]
    readonly property TabManager tabManager: tabManager
    readonly property WindowDialogs dialogs: dialogs
    readonly property WindowMenus menus: menus
    readonly property DragController drag: drag
    readonly property FileOpenFlow openFlow: openFlow
    readonly property WindowActions actions: actions
    readonly property PaneActions paneActions: paneActions
    readonly property WindowSidebarHost sidebar: sidebarHost
    readonly property FilesTopbar topbar: topbar
    readonly property PreviewOverlay preview: previewOverlay
    readonly property FloatingWindowControls windowControls: windowControls
    readonly property string chromeLayout: WindowLayout.effective(SettingsData.windowLayout, SettingsData.windowTitleBars)
    readonly property var activePane: splitView && activePaneIndex === 1 && secondPane ? secondPane : primaryPane
    readonly property string currentPath: activePane.path
    readonly property bool selectionBarShown: !overviewOpen && !activePane.editingPath && activePane.selection.count > 0
    readonly property bool dialogOpen: dialogs.anyOpen
    readonly property bool textEditing: surface.focusItem instanceof TextInput || surface.focusItem instanceof TextEdit
    readonly property bool sidebarFocused: sidebarHost.focused
    readonly property bool tabRowFocused: ItemTree.isInside(surface.focusItem, tabRow)
    readonly property bool shortcutsEnabled: !dialogOpen && !textEditing && !overviewOpen && !(preview?.open ?? false) && !dialogs.inlineSettingsOpen
    readonly property bool lastActive: WindowService.lastActiveId === windowId
    readonly property var terminalModes: ["hidden", "files", "bottom", "right"]
    readonly property bool terminalOpen: terminalMode !== "hidden"
    readonly property bool terminalSeeThrough: terminalOpen && (activeTerminal?.paperOpacity ?? 1) < 1
    readonly property real terminalMaxHeight: Math.max(FilesMetrics.terminalMinHeight, (surface.height - content.y - FilesMetrics.contentMarginV) * (1 - FilesMetrics.minimumPaneFraction))
    readonly property real terminalDockHeight: Math.min(terminalHeight, terminalMaxHeight)
    readonly property real terminalBottomInset: terminalMode === "bottom" ? terminalDockHeight + FilesMetrics.splitterWidth + FilesMetrics.contentMarginV : 0
    readonly property real terminalRightStart: clampTerminalStart(surface.width * (1 - terminalWidthRatio))
    readonly property real terminalRightInset: terminalMode === "right" ? surface.width - terminalRightStart + FilesMetrics.splitterWidth : 0
    readonly property var previewTarget: {
        const entries = selectedEntries();
        return entries.length === 1 && !activePane.archiveActive ? entries[0] : null;
    }
    readonly property bool previewExpandable: preview.supports(previewTarget)

    Component.onDestruction: FileOpsService.forget(opScope)

    title: tabManager.folderTitle(currentPath)
    implicitWidth: WindowFit.width(window, SessionData.windowWidth)
    implicitHeight: WindowFit.height(window, SessionData.windowHeight)
    minimumSize: WindowFit.minimumSize(window, FilesMetrics.windowMinWidth, FilesMetrics.windowMinHeight)
    color: "transparent"
    surfaceFormat.opaque: false
    visible: true

    onClosed: requestClose()

    WindowBlur {
        targetWindow: window
        blurEnabled: Theme.translucentWindows
        blurWidth: window.width
        blurHeight: window.height
    }
    onMaximizedChanged: SessionData.maximized = maximized

    onWidthChanged: {
        if (!maximized && backingWindowVisible)
            SessionData.windowWidth = width;
    }

    onHeightChanged: {
        if (!maximized && backingWindowVisible)
            SessionData.windowHeight = height;
    }

    onLastActiveChanged: {
        if (lastActive)
            pushSelection(true);
    }

    onActivePaneChanged: pushSelection()

    Component.onCompleted: {
        keepOwnBrowsing();
        const initial = WindowService.takePendingLocations(windowId);
        if (primary) {
            if (SettingsData.folderFor(SettingsData.startupFolder, "") !== "")
                SessionData.splitView = false;
            splitView = SessionData.splitView;
            splitRatio = SessionData.splitRatio;
            tabManager.restoreSession();
        } else {
            splitRatio = SessionData.splitRatio;
            tabManager.startFresh();
        }
        maximized = SessionData.maximized;
        terminalHeight = SessionData.terminalHeight;
        terminalWidthRatio = SessionData.terminalWidthRatio;
        if (primary)
            offerGtkImport();
        primaryPane.focusBody();
        if (initial.length > 0)
            openLocations(initial, true);
        pushSelection(true);
    }

    function claimToplevel() {
        if (!surface.windowActive)
            return;
        const active = ToplevelManager.activeToplevel;
        if (active && active.appId === "dev.duxlabs.files")
            toplevel = active;
    }

    function offerGtkImport() {
        if (!BookmarksService.importOffer)
            return;
        BookmarksService.declineImport();
        ToastService.show(I18n.tr("Import your %1 bookmarks?", "toast offering to copy the gtk file chooser bookmarks once, %1 is GTK").arg("GTK"), {
            "actionLabel": I18n.tr("Import", "toast action importing gtk bookmarks"),
            "duration": ToastService.offerDuration,
            "action": () => BookmarksService.importGtk(added => ToastService.info(I18n.tr("%1 bookmarks imported", "toast after importing gtk bookmarks").arg(added)))
        });
    }

    function requestClose() {
        closeRequested(false);
    }

    function confirmQuit() {
        if (!visible)
            visible = true;
        dialogs.confirmQuit();
    }

    function setSplitRatio(value) {
        splitRatio = Math.max(FilesMetrics.minimumPaneFraction, Math.min(1 - FilesMetrics.minimumPaneFraction, value));
        if (primary)
            SessionData.splitRatio = splitRatio;
    }

    function resizeSplit(fraction) {
        setSplitRatio(splitRatio + fraction);
    }

    function setTerminalHeight(value) {
        terminalHeight = Math.max(FilesMetrics.terminalMinHeight, Math.min(terminalMaxHeight, value));
        SessionData.terminalHeight = terminalHeight;
    }

    function clampTerminalStart(start) {
        return Math.max(surface.width * FilesMetrics.minimumPaneFraction, Math.min(surface.width - FilesMetrics.terminalMinWidth, start));
    }

    function setTerminalStart(start) {
        terminalWidthRatio = 1 - clampTerminalStart(start) / Math.max(1, surface.width);
        SessionData.terminalWidthRatio = terminalWidthRatio;
    }

    function setTerminalMode(mode) {
        if (mode !== "hidden" && !SandboxService.available("terminal"))
            return;
        const hadFocus = activeTerminal?.activeFocus ?? false;
        terminalMode = mode;
        if (terminalOpen) {
            startTerminal();
            activeTerminal?.forceActiveFocus();
            return;
        }
        if (hadFocus)
            activePane.focusBody();
    }

    function toggleTerminal() {
        setTerminalMode(terminalModes[(terminalModes.indexOf(terminalMode) + 1) % terminalModes.length]);
    }

    function hasTerminal(tabId) {
        for (let i = 0; i < terminals.count; i++) {
            if (terminals.get(i).tabId === tabId)
                return true;
        }
        return false;
    }

    function startTerminal() {
        const tabId = tabManager.currentTabId;
        if (tabId === 0 || hasTerminal(tabId))
            return;
        terminals.append({
            "tabId": tabId
        });
    }

    function stopTerminal(tabId) {
        clearBell(tabId);
        for (let i = 0; i < terminals.count; i++) {
            if (terminals.get(i).tabId !== tabId)
                continue;
            terminals.remove(i);
            return;
        }
    }

    function trackTerminal(view) {
        switch (true) {
        case view.current:
            activeTerminal = view;
            return;
        case activeTerminal === view:
            activeTerminal = null;
        }
    }

    function markBell(tabId) {
        if (tabId === tabManager.currentTabId && (activeTerminal?.activeFocus ?? false))
            return;
        if (!ringingTabs.includes(tabId))
            ringingTabs = ringingTabs.concat([tabId]);
    }

    function clearBell(tabId) {
        if (ringingTabs.includes(tabId))
            ringingTabs = ringingTabs.filter(id => id !== tabId);
    }

    function tabTitle(state) {
        const label = tabManager.tabLabel(state);
        return state && ringingTabs.includes(state.id) ? I18n.tr("🔔 %1", "tab title of a folder whose terminal rang its bell").arg(label) : label;
    }

    function endTerminal(tabId) {
        clearBell(tabId);
        if (tabId === tabManager.currentTabId) {
            if (activeTerminal?.activeFocus)
                activePane.focusBody();
            terminalMode = "hidden";
        }
        Qt.callLater(() => window.stopTerminal(tabId));
    }

    function openPath(path, inNewTab) {
        if (path === "")
            return;
        if (inNewTab) {
            tabManager.newTab(path, false);
            return;
        }
        activePane.navigate(path);
    }

    function openLocations(locations, fresh) {
        dialogs.closeInlineSettings();
        locations.forEach((location, index) => openLocation(location, index > 0 || (!fresh && SettingsData.openLocationIn === "tab")));
    }

    function openLocation(location, inNewTab) {
        switch (location.kind) {
        case "servers":
            dialogs.askServer();
            return;
        case "recent":
            openPath(RecentService.path, inNewTab);
            return;
        case "remote":
            dialogs.connectRemote(location.uri, location.password);
            return;
        case "archive":
            openArchive(location.path, inNewTab);
            return;
        }
        if ((location.select ?? []).length === 0) {
            openPath(location.path, inNewTab);
            return;
        }
        if (inNewTab)
            tabManager.newTab(location.path, false);
        activePane.reveal(location.select);
    }

    function openArchive(path, inNewTab) {
        if (SettingsData.archiveOpen === "browse" && ArchiveService.rootByName(path) === path) {
            ArchiveService.adopt(path);
            openPath(path, inNewTab);
            return;
        }
        openPath(FilePaths.parentOf(path), inNewTab);
        if (SettingsData.archiveOpen === "app") {
            activePane.reveal([path]);
            return;
        }
        openFlow.extractBeside(path, "enter");
    }

    function toggleSplit() {
        tabManager.captureTabs();
        splitView = !splitView;
        if (primary)
            SessionData.splitView = splitView;
        if (splitView)
            return;
        activePaneIndex = 0;
        primaryPane.focusBody();
    }

    function keepOwnBrowsing() {
        showHidden = showHidden;
        previewOpen = previewOpen;
    }

    function resolvePanes(keepBrowsingView) {
        for (const pane of [primaryPane, secondPane]) {
            if (pane && pane.path !== "")
                pane.resolveFolder(pane.path, keepBrowsingView ? pane.browsingView : "");
        }
    }

    function useForAllFolders() {
        const values = {
            "sortKey": activePane.sortKey,
            "sortDescending": activePane.sortDescending,
            "viewMode": activePane.viewMode
        };
        SettingsData.defaultSort = values.sortKey;
        SettingsData.defaultSortDescending = values.sortDescending;
        SettingsData.defaultView = values.viewMode;
        SessionData.remember(values);
        FolderViews.dropMatching(values);
    }

    function setShowHidden(show) {
        showHidden = show;
        SessionData.remember({
            "showHidden": show
        });
    }

    function closeOverview() {
        overviewOpen = false;
        activePane.focusBody();
    }

    function toggleOverview() {
        if (overviewOpen) {
            closeOverview();
            return;
        }
        overviewOpen = true;
    }

    function escapeBack() {
        if (overviewOpen) {
            closeOverview();
            return true;
        }
        if (sidebarHost.overlayOpen) {
            sidebarHost.leave();
            return true;
        }
        if (!activePane.resultsActive && activePane.nameFilter === "")
            return false;
        topbar.clearSearch();
        return true;
    }

    function selectedPaths() {
        return activePane.selection.paths;
    }

    function selectedEntries() {
        return activePane.selectedEntries;
    }

    function firstSelected() {
        return selectedEntries()[0] ?? null;
    }

    function absoluteSelection() {
        const paths = [];
        const pane = window.activePane;
        if (!pane || !pane.selection)
            return paths;
        for (const path of pane.selection.paths) {
            if (typeof path === "string" && path.startsWith("/"))
                paths.push(path);
        }
        return paths;
    }

    function sameSelection(a, b) {
        if (b === null || a.length !== b.length)
            return false;
        for (let i = 0; i < a.length; i++) {
            if (a[i] !== b[i])
                return false;
        }
        return true;
    }

    // Push only the active window's active-pane selection to the daemon's
    // single cache; force skips the content check (window focus or reconnect).
    function pushSelection(force) {
        if (!window.lastActive)
            return;
        const paths = absoluteSelection();
        if (!force && sameSelection(paths, window.pushedSelection))
            return;
        window.pushedSelection = paths;
        DuxFilesService.reportSelection(paths);
    }

    function editorContains(position) {
        const inTopbar = topbar.mapFromItem(surface, position.x, position.y);
        if (topbar.searchFocused && topbar.searchContains(inTopbar.x, inTopbar.y))
            return true;
        if (!window.splitView)
            return primaryPane.editingPath && topbar.pathContains(inTopbar.x, inTopbar.y);
        for (const pane of [primaryPane, secondPane]) {
            if (!pane || !pane.editingPath)
                continue;
            const inPane = pane.mapFromItem(surface, position.x, position.y);
            if (inPane.x >= FilesMetrics.paneBodyMarginH && inPane.x <= pane.width - FilesMetrics.paneBodyMarginH && inPane.y >= FilesMetrics.paneBodyMargin && inPane.y <= FilesMetrics.paneBodyMargin + FileBrowserMetrics.pathPillHeight)
                return true;
        }
        return false;
    }

    function dismissEditors(position) {
        for (const pane of [primaryPane, secondPane]) {
            if (!pane)
                continue;
            const local = pane.mapFromItem(surface, position.x, position.y);
            pane.dismissPathEditor(local.x, local.y);
        }
        if (!topbar.searchFocused)
            return;
        const local = topbar.mapFromItem(surface, position.x, position.y);
        if (!topbar.searchContains(local.x, local.y))
            activePane.focusBody();
    }

    Connections {
        target: SettingsData

        function onDefaultViewChanged() {
            SessionData.remember({
                "viewMode": SettingsData.defaultView
            });
            window.resolvePanes();
        }

        function onDefaultSortChanged() {
            SessionData.remember({
                "sortKey": SettingsData.defaultSort
            });
            window.resolvePanes(true);
        }

        function onDefaultSortDescendingChanged() {
            SessionData.remember({
                "sortDescending": SettingsData.defaultSortDescending
            });
            window.resolvePanes(true);
        }

        function onShowHiddenChanged() {
            window.setShowHidden(SettingsData.showHidden);
        }
    }

    ServiceErrorToasts {
        active: window.lastActive
    }

    Connections {
        target: BookmarksService

        function onImportOfferChanged() {
            window.offerGtkImport();
        }
    }

    Connections {
        target: DevicesService

        function onMountsRemoved(paths) {
            tabManager.closeMounts(paths);
        }
    }

    Connections {
        target: NetworkService

        function onMountsAdded(paths) {
            tabManager.reloadMounts(paths);
        }

        function onMountsRemoved(paths) {
            tabManager.closeMounts(paths);
        }
    }

    Connections {
        target: window.activePane?.selection

        function onPathsChanged() {
            window.pushSelection();
        }
    }

    Connections {
        target: window.activePane

        function onSelectionChanged() {
            window.pushSelection();
        }
    }

    Connections {
        target: DuxFilesService

        function onConnectedChanged() {
            if (!DuxFilesService.connected) {
                window.pushedSelection = null;
                return;
            }
            window.pushSelection(true);
        }
    }

    TabManager {
        id: tabManager

        panes: window.panes
        activePane: window.activePane
        activePaneIndex: window.activePaneIndex
        primary: window.primary
        onActivePaneRequested: index => window.activePaneIndex = index
        onDropRequested: (paths, dest, action) => window.drag.applyDrop(paths, dest, action)
        onTabsClosed: ids => ids.forEach(id => window.stopTerminal(id))
        onCurrentTabIdChanged: {
            if (window.terminalOpen)
                window.startTerminal();
        }
    }

    ListModel {
        id: terminals
    }

    component WindowPane: FilesPane {
        id: pane

        property int paneIndex: 0

        active: window.activePaneIndex === paneIndex
        framed: false
        internalPreview: false
        showHidden: window.showHidden
        previewOpen: window.previewOpen
        showActiveOutline: window.splitView
        bottomInset: active && window.selectionBarShown ? FilesMetrics.selectionBarRoom : 0
        gridResize: {
            if (!sidebarHost.sliding || pane.viewMode !== "grid")
                return Qt.point(0, 0);
            const share = !window.splitView ? 1 : pane.paneIndex === 0 ? window.splitRatio : 1 - window.splitRatio;
            const narrow = card.widthDelta(sidebarHost.dockedFullWidth) * share;
            const wide = card.widthDelta(FilesMetrics.contentMarginH) * share;
            return sidebarHost.dockedOpen ? Qt.point(wide, narrow) : Qt.point(narrow, wide);
        }
        cutSet: window.cutSet
        onActivateRequested: entry => window.openFlow.activate(entry)
        onOpenRequested: entries => window.openFlow.openEntries(entries)
        onTabRequested: path => window.tabManager.newTab(path, true)
        onPathMenuRequested: (path, pointX, pointY) => window.menus.presentPlaceMenu("folder", path, pane, pointX, pointY)
        onItemMenuRequested: (index, pointX, pointY, modifiers) => window.menus.showItemMenu(pointX, pointY)
        onBackgroundMenuRequested: (pointX, pointY) => window.menus.showBackgroundMenu(pointX, pointY)
        onDropRequested: (paths, dest, action) => window.drag.applyDrop(paths, dest, action)
        onDragRequested: (paths, entry) => window.drag.beginDrag(paths, entry)
        onRenameRequested: (target, name) => FileOpsService.rename(target, name, window.opScope)
        onSortRequested: key => pane.toggleSort(key)
        onColumnsMenuRequested: (pointX, pointY) => window.menus.showColumnsMenu(pointX, pointY)
        onFocusRequested: {
            window.activePaneIndex = paneIndex;
            if (window.sidebarFocused)
                pane.focusBody();
        }
        onPreviewToggleRequested: window.actions.runAction("togglePreview")
        onPreviewKeyRequested: (action, step) => previewDrawer.handleKey(action, step)
        onServerDialogRequested: window.dialogs.askServer()
        onConnectFailed: (uri, result) => window.dialogs.presentServer(uri, result)
        onRestoreRequested: window.actions.runAction("restore")
        onEmptyTrashRequested: window.actions.runAction("emptyTrash")
        onRemoveFromRecentRequested: window.actions.runAction("removeFromRecent")
        onClearRecentRequested: window.actions.runAction("clearRecent")
        onExtractRequested: everything => window.actions.runAction(everything ? "extractAll" : "extractTo")
        onArchivePasswordRequested: archive => FileOpsService.unlockArchive(archive)
        onFilterRequested: text => topbar.openFilter(text)
        onFilterFocusRequested: topbar.focusFilter()
        onPathChanged: {
            window.tabManager.captureTabs();
            if (!window.tabManager.applyingTab)
                FolderHistory.visit(path);
        }
    }

    Rectangle {
        anchors.fill: parent
        visible: !window.terminalSeeThrough || window.dialogs.inlineSettingsOpen
        color: Theme.windowSurface
    }

    Item {
        id: surface

        anchors.fill: parent
        visible: !window.dialogs.inlineSettingsOpen
        readonly property bool isFloatingWindowSurface: true
        readonly property color surfaceColor: window.color
        readonly property bool windowActive: Window.active
        readonly property Item focusItem: Window.activeFocusItem

        LayoutMirroring.enabled: I18n.isRtl
        LayoutMirroring.childrenInherit: true

        Shape {
            id: backdrop

            anchors.fill: parent
            visible: window.terminalSeeThrough
            preferredRendererType: Shape.CurveRenderer

            ShapePath {
                strokeColor: "transparent"
                fillColor: Theme.windowSurface
                fillRule: ShapePath.OddEvenFill

                PathRectangle {
                    width: backdrop.width
                    height: backdrop.height
                }

                PathRectangle {
                    x: terminalDock.x
                    y: terminalDock.y
                    width: terminalDock.width
                    height: terminalDock.height
                    radius: FilesMetrics.paneRadius
                }
            }
        }

        FocusFallback {
            onTriggered: {
                if (window.dialogs.inlineSettingsOpen) {
                    inlineSettingsLoader.item?.focusStart();
                    return;
                }
                if (!window.overviewOpen)
                    window.activePane.focusBody();
            }
        }

        WheelHandler {
            property var forwardedScroller: null

            acceptedDevices: PointerDevice.Mouse | PointerDevice.TouchPad
            acceptedModifiers: Qt.NoModifier
            enabled: !window.dialogOpen
            onWheel: event => {
                forwardedScroller = sidebarHost.dockedScrollerAt(surface, event.x, event.y) ?? window.activePane.scroller;
                if (!forwardedScroller?.forwardWheel) {
                    event.accepted = false;
                    return;
                }
                forwardedScroller.forwardWheel(event);
            }
            onActiveChanged: {
                if (active)
                    return;
                forwardedScroller?.forwardWheelEnd();
                forwardedScroller = null;
            }
        }

        onWindowActiveChanged: {
            if (!windowActive)
                return;
            WindowService.activate(window.windowId);
            window.claimToplevel();
            ClipboardService.refresh();
            TrashService.refresh();
            RecentService.refresh();
            primaryPane.refreshOnActivate();
            window.secondPane?.refreshOnActivate();
        }

        Keys.onPressed: event => {
            if (window.textEditing)
                return;
            if (window.overviewOpen) {
                if (event.key === Qt.Key_Tab || event.key === Qt.Key_Backtab)
                    return;
                if (event.key === Qt.Key_Escape)
                    window.closeOverview();
                event.accepted = true;
                return;
            }
            if (!window.sidebarFocused && !ItemTree.isInside(surface.focusItem, window.activePane)) {
                window.activePane.handleStrayKey(event);
                if (event.accepted)
                    return;
            }
            switch (event.key) {
            case Qt.Key_Escape:
                if (!window.escapeBack())
                    return;
                break;
            default:
                if (window.sidebarFocused || !window.actions.handleVimKey(event))
                    return;
            }
            event.accepted = true;
        }

        Item {
            id: tabBand

            readonly property real trailingReserve: header.ownButtons ? header.rowReserve : FilesMetrics.contentMarginH

            anchors.top: parent.top
            anchors.topMargin: handleLoader.height
            anchors.left: parent.left
            anchors.right: parent.right
            height: handleLoader.active ? tabRow.height : Math.max(tabRow.height, DC.Style.windowChromeHeight)
            enabled: !window.preview.open

            DWindowDragArea {
                anchors.fill: parent
                // Also the margin beside a handle, which only grabs its middle.
                anchors.topMargin: -tabBand.anchors.topMargin
                controls: header.compositorDecorated ? null : windowControls
                onMenuRequested: at => window.menus.presentWindowMenu(tabBand, at.x, at.y)
            }

            DActionButton {
                id: sidebarToggle

                anchors.left: parent.left
                anchors.leftMargin: DC.Style.windowChromeColumn - width / 2
                y: tabRow.y + tabRow.contentCenter - height / 2
                z: 1
                focusPolicy: Qt.TabFocus
                buttonSize: DC.Style.windowButtonSize
                iconName: sidebarHost.dockedOpen ? "menu_open" : "menu"
                iconSize: Theme.iconSizeMedium
                iconColor: Theme.onSurfaceVariant
                tooltipText: I18n.tr("Toggle sidebar", "tooltip on the button showing or hiding the sidebar")
                onClicked: sidebarHost.toggle()
            }

            DTabStrip {
                id: tabRow

                anchors.right: parent.right
                anchors.bottom: parent.bottom
                anchors.left: sidebarToggle.right
                anchors.leftMargin: tabRow.buttonMargin
                anchors.rightMargin: tabBand.trailingReserve
                height: implicitHeight
                tabMinWidth: FilesMetrics.tabMinWidth
                tabMaxWidth: FilesMetrics.tabMaxWidth
                addTooltip: I18n.tr("New tab", "tooltip on the button opening a new tab")
                dropEnabled: true
                dropHoverDelay: FilesMetrics.tabHoverDelay
                model: window.tabManager.tabModel
                currentIndex: window.tabManager.currentTab
                tabInfo: index => ({
                            "title": window.tabTitle(window.tabManager.tabs[index]),
                            "icon": "folder"
                        })
                onActivated: index => window.tabManager.selectTab(index)
                // closeTab keeps the last tab, which covers a middle click on it.
                onCloseRequested: index => window.tabManager.closeTab(index)
                onAddRequested: window.tabManager.newTab("", false)
                onDropHovered: index => window.tabManager.selectTab(index)
                onDropped: (index, drop) => window.tabManager.dropOnTab(index, drop)
                onMoveRequested: (from, to) => window.tabManager.moveTab(from, to)
                onContextMenuRequested: (index, item, at) => window.menus.presentTabMenu(index, item, at.x, at.y)
            }

            DWindowHeader {
                id: header

                readonly property bool ownButtons: visible && !compositorDecorated

                anchors.top: parent.top
                anchors.right: parent.right
                height: parent.height
                visible: window.chromeLayout === "integrated"
                buttonsOnly: true
                buttonsDivider: true
                controls: windowControls
                onCloseRequested: window.requestClose()
            }
        }

        Rectangle {
            id: topbarBand

            anchors.top: tabBand.bottom
            anchors.left: parent.left
            anchors.right: parent.right
            height: topbar.height + FilesMetrics.cardPadding * 2
            // The connected tabs' fill, so the current tab runs into the band without a seam.
            color: Theme.foregroundColor(Theme.cardSurface, true)
            enabled: !window.preview.open

            FilesTopbar {
                id: topbar

                anchors.verticalCenter: parent.verticalCenter
                anchors.left: parent.left
                anchors.right: parent.right
                anchors.leftMargin: DC.Style.windowChromeColumn - FilesMetrics.topbarControlSize / 2
                anchors.rightMargin: DC.Style.windowChromeColumn - FilesMetrics.topbarControlSize / 2
                splitView: window.splitView
                backEnabled: window.activePane.canGoBack
                forwardEnabled: window.activePane.canGoForward
                upEnabled: window.activePane.canGoUp
                sortKey: window.activePane.effectiveSortKey
                sortDescending: window.activePane.effectiveSortDescending
                resultsActive: window.activePane.resultsActive
                compact: sidebarHost.compact
                sidebarShown: sidebarHost.dockedOpen
                showViewControls: false
                showSidebarToggle: false
                flatNavigation: true
                hostsPath: true
                pathEditing: window.activePane.editingPath
                placeTitle: window.splitView ? window.title : window.activePane.placeTitle
                showTabOverview: true
                overviewOpen: window.overviewOpen
                tabCount: window.tabManager.tabs.length
                showJobs: !sidebarHost.dockedOpen
                viewMode: window.activePane.viewMode
                folderRemembered: window.activePane.folderRemembered
                folderHasSettings: window.activePane.hasFolderSettings
                previewOpen: window.previewOpen
                terminalMode: window.terminalMode
                previewExpandable: window.previewExpandable
                trashActive: window.activePane.trashActive
                recentActive: window.activePane.recentActive
                readOnly: window.activePane.archiveActive
                filterText: window.activePane.nameFilter
                currentPath: window.currentPath
                onFilterChanged: text => window.activePane.nameFilter = text
                onSearchRequested: query => window.activePane.startSearch(query, null)
                onSearchCleared: {
                    window.activePane.closeSearch();
                    window.activePane.focusBody();
                }
                onLocationRequested: location => {
                    window.openLocation(location, false);
                    window.activePane.focusBody();
                }
                onResultsRequested: {
                    window.activePane.focusBody();
                    window.activePane.body.jumpTo(0, Qt.NoModifier);
                }
                onOverviewToggled: window.toggleOverview()
                onOverviewDropHovered: window.overviewOpen = true
                onSettingsRequested: window.dialogs.openSettings()
                onShortcutsRequested: window.actions.runAction("shortcuts")
                onSidebarToggled: sidebarHost.toggle()
                onBackRequested: window.activePane.back()
                onForwardRequested: window.activePane.forward()
                onUpRequested: window.activePane.up()
                onSplitToggled: window.toggleSplit()
                onSortKeySelected: key => window.activePane.sortBy(key)
                onSortDirectionToggled: window.activePane.flipSort()
                onViewModeSelected: mode => window.activePane.setViewMode(mode)
                onPreviewToggled: window.actions.runAction("togglePreview")
                onCopyPathRequested: window.paneActions.copyText(window.currentPath)
                onNewFolderRequested: window.actions.runAction("newFolder")
                onNewDocumentRequested: (parentMenu, row) => window.menus.showNewDocumentSubmenu(parentMenu, row)
                onColumnsMenuRequested: (parentMenu, row) => window.menus.showColumnsSubmenu(parentMenu, row)
                onZoomRequested: step => window.activePane.body.zoomBy(step)
                onUseForAllFoldersRequested: window.useForAllFolders()
                onResetFolderRequested: window.activePane.resetFolder()
                onPreviewExpandRequested: window.actions.runAction("previewExpand")
                onReloadRequested: window.actions.runAction("reload")
                onTerminalRequested: window.actions.runAction("openTerminal")
                onTerminalModeSelected: mode => window.setTerminalMode(mode)
                onPropertiesRequested: window.actions.runAction("properties")
                onNewWindowRequested: window.actions.runAction("newWindow")
                onCloseWindowRequested: window.requestClose()
            }
        }

        Item {
            id: content

            anchors.top: topbarBand.bottom
            anchors.bottom: parent.bottom
            anchors.left: parent.left
            anchors.right: parent.right
            anchors.topMargin: FilesMetrics.contentMarginV
            anchors.bottomMargin: Math.max(FilesMetrics.contentMarginV, window.terminalBottomInset) + (window.terminalMode === "files" ? terminalDock.height + FilesMetrics.splitterWidth : 0)
            anchors.leftMargin: Math.max(FilesMetrics.contentMarginH, sidebarHost.dockedWidth)
            anchors.rightMargin: Math.max(FilesMetrics.contentMarginH, window.terminalRightInset)
            enabled: !window.preview.open

            Item {
                id: card

                readonly property color surfaceColor: bodySegment.color
                readonly property real minimumWidth: topbar.minimumWidth + FilesMetrics.cardPadding * 2

                function widthDelta(sidebarWidth) {
                    const available = content.width + content.anchors.leftMargin - sidebarWidth;
                    const drawer = previewDrawer.open ? previewDrawer.widthFor(available) : 0;
                    return available - drawer - width;
                }

                anchors.top: parent.top
                anchors.bottom: footer.top
                anchors.bottomMargin: Theme.groupedListGap
                anchors.left: parent.left
                anchors.right: previewDrawer.left

                CardSegment {
                    id: bodySegment

                    first: true
                    anchors.top: parent.top
                    anchors.bottom: parent.bottom
                }

                Item {
                    id: panesRow

                    anchors.top: parent.top
                    anchors.bottom: parent.bottom
                    anchors.left: parent.left
                    anchors.right: parent.right
                    visible: !window.overviewOpen

                    readonly property real usableWidth: width - (window.splitView ? FilesMetrics.splitterWidth : 0)

                    WindowPane {
                        id: primaryPane

                        anchors.top: parent.top
                        anchors.bottom: parent.bottom
                        anchors.left: parent.left
                        width: window.splitView ? panesRow.usableWidth * window.splitRatio : panesRow.width
                        pathBarHost: window.splitView ? null : topbar.pathSlot
                    }

                    PaneSplitter {
                        id: splitter

                        anchors.top: parent.top
                        anchors.bottom: parent.bottom
                        anchors.left: primaryPane.right
                        visible: window.splitView
                        onMoved: delta => window.resizeSplit(delta / Math.max(1, panesRow.usableWidth))
                        onReset: window.setSplitRatio(0.5)
                    }

                    Loader {
                        id: splitLoader

                        anchors.top: parent.top
                        anchors.bottom: parent.bottom
                        anchors.left: splitter.right
                        anchors.right: parent.right
                        active: window.splitView
                        sourceComponent: WindowPane {
                            paneIndex: 1
                        }
                        onLoaded: {
                            if (window.tabManager.tabs.length === 0)
                                return;
                            const stored = window.tabManager.tabState(window.tabManager.currentTab)?.panes?.[1];
                            item.restoreState(stored ?? {
                                "path": primaryPane.path
                            });
                            window.tabManager.leaveMissingFolder(item);
                        }
                    }

                    Loader {
                        id: selectionBar

                        readonly property real paneCenter: window.activePane === primaryPane ? primaryPane.x + primaryPane.width / 2 : splitLoader.x + splitLoader.width / 2
                        property real fade: 0

                        // Centered on the active pane but kept inside the row, so a narrow split pane cannot clip it.
                        x: Math.max(0, Math.min(panesRow.width - width, paneCenter - width / 2))
                        y: panesRow.height - height - FilesMetrics.selectionBarMargin
                        active: window.selectionBarShown || fade > 0
                        sourceComponent: SelectionToolbar {
                            shown: window.selectionBarShown
                            count: window.activePane.selection.count
                            bytes: window.activePane.body.selectedBytes()
                            actionsShown: !window.activePane.virtualActive && !window.activePane.archiveActive
                            onFadeChanged: selectionBar.fade = fade
                            onCleared: window.activePane.selection.clear()
                            onActionRequested: action => window.actions.runAction(action)
                        }
                    }
                }

                Loader {
                    anchors.fill: panesRow
                    active: window.overviewOpen
                    sourceComponent: TabOverview {
                        tabs: window.tabManager.tabs
                        currentIndex: window.tabManager.currentTab
                        titleFor: state => window.tabManager.tabLabel(state)
                        pathFor: (state, index) => window.tabManager.tabPathAt(index)
                        showHidden: window.showHidden
                        onTabSelected: index => {
                            window.tabManager.selectTab(index);
                            window.closeOverview();
                        }
                        onTabClosed: index => window.tabManager.closeTab(index)
                        onTabAdded: {
                            window.tabManager.newTab("", false);
                            window.closeOverview();
                        }
                        onTabDropped: (index, drop) => {
                            window.tabManager.dropOnTab(index, drop);
                            window.closeOverview();
                        }
                        onNewTabDropped: drop => {
                            window.tabManager.newTab("", true);
                            window.tabManager.dropOnTab(window.tabManager.tabs.length - 1, drop);
                            window.closeOverview();
                        }
                    }
                }
            }

            CardSegment {
                id: footer

                last: true
                anchors.bottom: parent.bottom
                anchors.right: previewDrawer.left
                height: statusBar.implicitHeight + FilesMetrics.cardPadding * 2
            }

            StatusBar {
                id: statusBar

                anchors.fill: footer
                anchors.margins: FilesMetrics.cardPadding
                total: window.activePane.itemTotal
                hidden: window.activePane.hiddenTotal
                hint: window.activePane.selectionHint
                viewMode: window.activePane.viewMode
                viewModes: topbar.viewModes
                previewOpen: window.previewOpen
                previewLabel: topbar.previewLabel
                sortKeys: topbar.activeSortKeys
                sortKey: window.activePane.effectiveSortKey
                sortDescending: window.activePane.effectiveSortDescending
                onViewModeSelected: mode => window.activePane.setViewMode(mode)
                onPreviewToggled: window.actions.runAction("togglePreview")
                onSortKeySelected: key => window.activePane.sortBy(key)
                onSortDirectionToggled: window.activePane.flipSort()
            }

            FilePreviewDrawer {
                id: previewDrawer

                anchors.top: parent.top
                chipColor: Theme.cardSurface
                rowColor: Theme.chipLayer
                viewMinimum: card.minimumWidth
                closable: false
                anchors.bottom: parent.bottom
                anchors.right: parent.right
                body: window.activePane.body
                mountRoots: NetworkService.gvfsMounts
                open: window.previewOpen && !window.activePane.body.columnsMode && !window.activePane.archiveActive
                available: content.width
                preferredWidth: CacheData.previewWidth
                onResized: width => window.activePane.setPreviewWidth(width)
                onFocusRequested: window.activePane.focusRequested()
            }
        }

        PaneSplitter {
            id: terminalSplitter

            anchors.left: terminalDock.left
            anchors.right: terminalDock.right
            anchors.bottom: terminalDock.top
            orientation: Qt.Vertical
            visible: window.terminalOpen && window.terminalMode !== "right"
            onMoved: delta => window.setTerminalHeight(terminalDock.height - delta)
            onReset: window.setTerminalHeight(FilesMetrics.terminalDefaultHeight)
        }

        PaneSplitter {
            id: terminalSideSplitter

            anchors.right: terminalDock.left
            anchors.top: terminalDock.top
            anchors.bottom: terminalDock.bottom
            visible: window.terminalOpen && window.terminalMode === "right"
            onMoved: delta => window.setTerminalStart(window.terminalRightStart + delta)
            onReset: window.setTerminalStart(surface.width * (1 - FilesMetrics.terminalDefaultWidthRatio))
        }

        Item {
            id: terminalDock

            readonly property bool atRight: window.terminalMode === "right"

            anchors.left: parent.left
            anchors.right: parent.right
            anchors.bottom: parent.bottom
            anchors.bottomMargin: FilesMetrics.contentMarginV
            anchors.rightMargin: FilesMetrics.contentMarginH
            anchors.leftMargin: {
                switch (window.terminalMode) {
                case "right":
                    return window.terminalRightStart;
                case "bottom":
                    return FilesMetrics.contentMarginH;
                default:
                    return Math.max(FilesMetrics.contentMarginH, sidebarHost.dockedWidth);
                }
            }
            height: atRight ? surface.height - content.y - FilesMetrics.contentMarginV : window.terminalDockHeight
            visible: window.terminalOpen

            Repeater {
                model: terminals

                TerminalView {
                    id: view

                    required property int tabId
                    readonly property bool current: tabId === window.tabManager.currentTabId

                    anchors.fill: parent
                    visible: current
                    transport: window.terminalTransport
                    directory: window.tabManager.tabPath(tabId)
                    onCurrentChanged: {
                        window.trackTerminal(view);
                        if (current)
                            window.clearBell(tabId);
                    }
                    onActiveFocusChanged: {
                        if (activeFocus)
                            window.clearBell(tabId);
                    }
                    onRang: features => {
                        if (features.includes("attention"))
                            window.markBell(tabId);
                    }
                    onExited: window.endTerminal(tabId)
                    onFailed: response => window.openFlow.reportError(response)
                    Component.onCompleted: window.trackTerminal(view)
                    Component.onDestruction: {
                        if (window.activeTerminal === view)
                            window.activeTerminal = null;
                    }
                }
            }
        }

        WindowSidebarHost {
            id: sidebarHost

            contentMinWidth: Math.max(FilesMetrics.windowMinWidth, card.minimumWidth + FilesMetrics.contentMarginH + (previewDrawer.open ? FilesMetrics.previewMinWidth : 0))
            anchors.fill: parent
            dockedTop: content.y
            anchors.bottomMargin: Math.max(0, window.terminalBottomInset - FilesMetrics.sidebarPadding)
            anchors.rightMargin: window.terminalRightInset
            mainWindow: window
            focusItem: surface.focusItem
            enabled: !window.preview.open
        }

        DragController {
            id: drag

            anchors.fill: parent
            anchorItem: surface
            opScope: window.opScope
            currentPath: window.currentPath
            internalOnly: window.activePane.archiveActive
            onTrashRequested: (paths, subject) => window.paneActions.trashPaths(paths, subject)
        }

        Item {
            readonly property bool editorActive: primaryPane.editingPath || (window.secondPane?.editingPath ?? false) || topbar.searchFocused

            anchors.fill: parent
            z: 1

            HoverHandler {
                id: hoverTracker

                enabled: parent.editorActive
            }

            HoverHandler {
                enabled: parent.editorActive && !window.editorContains(hoverTracker.point.position)
                blocking: true
                cursorShape: Qt.ArrowCursor
            }

            TapHandler {
                acceptedButtons: Qt.LeftButton | Qt.RightButton | Qt.MiddleButton
                enabled: parent.editorActive
                onPressedChanged: {
                    if (pressed)
                        window.dismissEditors(point.position);
                }
            }
        }

        PaneActions {
            id: paneActions

            opScope: window.opScope
            panes: [window.activePane].concat(window.panes)
        }

        PreviewOverlay {
            id: previewOverlay

            anchors.fill: parent
            onClosed: window.activePane.focusBody()
        }
    }

    Loader {
        id: inlineSettingsLoader

        anchors.fill: parent
        active: window.dialogs.inlineSettingsOpen
        onLoaded: item.focusStart()
        onActiveChanged: {
            if (!active)
                window.activePane.focusBody();
        }

        sourceComponent: SettingsView {
            hostWindow: window
            windowControls: window.windowControls
            chromeLayout: window.chromeLayout
            topInset: handleLoader.height
            inline: true
            onCloseRequested: window.dialogs.closeInlineSettings()
            onWindowCloseRequested: window.requestClose()
        }
    }

    // After the surface, so the resize edges win over the tab band.
    FloatingWindowControls {
        id: windowControls

        targetWindow: window
    }

    // After the resize edges, so the top edge under the grip moves the window instead.
    Loader {
        id: handleLoader

        anchors.top: parent.top
        anchors.horizontalCenter: parent.horizontalCenter
        active: window.chromeLayout === "handle"
        height: active ? implicitHeight : 0
        sourceComponent: DWindowHandle {
            controls: windowControls
            onCloseRequested: window.requestClose()
        }
    }

    Instantiator {
        model: Shortcuts.bound("window")

        Shortcut {
            required property var modelData

            enabled: window.shortcutsEnabled && (modelData.id !== "contextMenu" || !(window.sidebarFocused || window.tabRowFocused))
            sequences: modelData.keys
            onActivated: window.actions.runAction(modelData.id)
        }
    }

    Instantiator {
        model: Shortcuts.bound("selection")

        Shortcut {
            required property var modelData

            enabled: window.shortcutsEnabled && !window.sidebarFocused && window.selectedPaths().length > 0
            sequences: modelData.keys
            onActivated: window.actions.runAction(modelData.id)
        }
    }

    Instantiator {
        model: FilesMetrics.tabShortcutCount

        Shortcut {
            required property int index

            enabled: window.shortcutsEnabled
            sequence: "Alt+" + (index + 1)
            onActivated: window.tabManager.selectTab(index)
        }
    }

    Instantiator {
        model: Shortcuts.bound("path")

        Shortcut {
            required property var modelData

            enabled: !window.dialogOpen && (!window.dialogs.inlineSettingsOpen || modelData.id === "settings")
            sequences: window.textEditing ? modelData.keys.filter(key => key.length > 1) : modelData.keys
            onActivated: window.actions.runAction(modelData.id)
        }
    }

    WindowMenus {
        id: menus

        anchors.fill: parent
        mainWindow: window
        anchorItem: surface
    }

    WindowDialogs {
        id: dialogs

        mainWindow: window
    }

    FileOpenFlow {
        id: openFlow

        mainWindow: window
    }

    WindowActions {
        id: actions

        mainWindow: window
    }

    Connections {
        target: ToplevelManager
        function onActiveToplevelChanged() {
            window.claimToplevel();
        }
    }

    Toast {
        x: surface.x + content.x + card.x
        y: surface.y + content.y + card.y
        width: card.width
        height: card.height
        shown: window.lastActive
    }
}
