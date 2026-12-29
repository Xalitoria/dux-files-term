pragma ComponentBehavior: Bound

import QtQuick
import QtQuick.Shapes
import Quickshell
import qs.Common
import qs.Services
import qs.DCommon.Widgets
import qs.DCommon.FileBrowser
import "../DCommon/Common/WheelInput.js" as WheelInput
import "../DCommon/Widgets/ScrollConstants.js" as Scroll

Rectangle {
    id: term

    required property string directory

    property var transport: DuxFilesService

    property string sessionId: ""
    property string topic: ""
    property bool follows: false
    property int seq: 0
    property int cols: 0
    property int rows: 0
    property var colors: ({})
    property var behavior: ({})
    property string primaryText: ""
    property int mouse: 0
    property int scrolled: 0
    property int scrollback: 0
    property bool scrollRecent: false
    property var selStart: null
    property var selEnd: null
    property var selAnchor: null
    property int clicks: 0
    property real lastPress: 0
    property int lastPressCell: -1
    property int lastFrameSeq: 0
    property int searchSeq: 0
    property int selectionVersion: 0
    property bool needsSync: false
    property bool forceSync: false
    property bool syncQueued: false
    property bool needsResize: false
    property var lineStore: []
    property var rowSlots: []
    readonly property var emptyRun: ({
            "x": 0,
            "w": 0,
            "t": ""
        })
    property var images: ({})
    property var placements: []
    property var matches: []
    property bool searching: false
    property int matchCount: 0
    property int matchIndex: 0
    property alias searchQuery: searchField.text
    property var cursor: ({
            "x": 0,
            "y": 0,
            "visible": false
        })
    property real wheelRemainder: 0
    property int pendingScroll: 0
    property bool scrollInFlight: false
    property bool blinkVisible: true
    property bool linkHover: false
    readonly property var life: ({
            "alive": true
        })

    readonly property real cellWidth: Math.max(1, glyph.advanceWidth)
    readonly property real cellHeight: Math.max(1, Math.ceil(metrics.height))
    readonly property real boxStretch: boxInk.tightBoundingRect.height > 0 ? (cellHeight + 1) / boxInk.tightBoundingRect.height : 1
    readonly property real brailleStretch: brailleInk.tightBoundingRect.height > brailleDot.tightBoundingRect.height ? cellHeight / 4 * 3 / (brailleInk.tightBoundingRect.height - brailleDot.tightBoundingRect.height) : 1
    readonly property int fitCols: Math.floor((width - 2 * FilesMetrics.terminalPadding) / cellWidth)
    readonly property int fitRows: Math.floor((height - 2 * FilesMetrics.terminalPadding) / cellHeight)

    signal exited
    signal failed(var response)
    signal rang(var features)

    readonly property color paper: colors.bg ? colors.bg : Theme.foregroundColor(Theme.cardSurface, true)
    readonly property color ink: colors.fg ? colors.fg : Theme.surfaceText
    readonly property color cursorColor: colors.cursor ? colors.cursor : Theme.primary
    readonly property real paperOpacity: colors.opacity ?? 1
    readonly property string rightClick: behavior.rightClick || "menu"
    readonly property string middleClick: behavior.middleClick || "primaryPaste"
    readonly property real wheelLines: behavior.wheelLines > 0 ? behavior.wheelLines : FilesMetrics.terminalWheelLines
    readonly property var bellFeatures: behavior.bell ?? ["attention"]
    readonly property bool scrollable: SettingsData.scrollbarsEnabled && scrollback > 0
    readonly property bool customSelection: !!(colors.selectionBg || colors.selectionFg)
    readonly property color selectionPaper: colors.selectionBg ? colors.selectionBg : ink
    readonly property string cursorShape: cursor.shape || behavior.cursorShape || "block"
    readonly property bool cursorBlinks: cursor.shape ? !!cursor.blink : !!behavior.cursorBlink
    readonly property int baseFontSize: behavior.fontSize > 0 ? Math.round(behavior.fontSize * 4 / 3) : Theme.fontSizeMedium

    radius: FilesMetrics.paneRadius
    color: Qt.rgba(paper.r, paper.g, paper.b, paperOpacity)
    border.width: activeFocus ? Theme.outlineWidthFocused : 0
    border.color: Theme.primary
    clip: true
    activeFocusOnTab: true

    Component.onCompleted: open()

    Component.onDestruction: {
        life.alive = false;
        close();
    }

    onDirectoryChanged: follow()
    onMouseChanged: wheelRemainder = 0
    onWheelLinesChanged: wheelRemainder = 0
    onActiveFocusChanged: request("terminal.focus", {
        "focused": activeFocus
    })
    onCursorChanged: {
        blinkVisible = true;
        if (blinkTimer.running)
            blinkTimer.restart();
    }
    onFitColsChanged: scheduleResize()
    onFitRowsChanged: scheduleResize()
    onCellWidthChanged: {
        scheduleResize();
        scheduleSync(true);
    }
    onCellHeightChanged: {
        scheduleResize();
        scheduleSync(true);
    }
    onInkChanged: scheduleSync(true)
    onPaperChanged: scheduleSync(true)
    onBoxStretchChanged: scheduleSync(true)
    onBrailleStretchChanged: scheduleSync(true)
    onVisibleChanged: {
        if (!visible) {
            trimRowPools();
            return;
        }
        if (needsSync && syncRows(forceSync)) {
            needsSync = false;
            forceSync = false;
        }
        if (needsResize) {
            needsResize = false;
            resizeDebounce.restart();
        }
    }

    function scheduleSync(force) {
        needsSync = true;
        if (force)
            forceSync = true;
        if (!visible || syncQueued || rows === 0)
            return;
        syncQueued = true;
        Qt.callLater(flushSync);
    }

    function flushSync() {
        syncQueued = false;
        if (!life.alive || !visible || !needsSync)
            return;
        if (!syncRows(forceSync))
            return;
        needsSync = false;
        forceSync = false;
    }

    function trimRowPools() {
        for (const slot of rowSlots) {
            if (slot)
                slot.trim();
        }
    }

    function scheduleResize() {
        if (!visible) {
            needsResize = true;
            return;
        }
        resizeDebounce.restart();
    }

    function ensureRowSlots() {
        if (rowSlots.length === rows)
            return true;
        if (rowsRepeater.count !== rows)
            return false;
        const slots = new Array(rows);
        for (let y = 0; y < rows; y++) {
            const item = rowsRepeater.itemAt(y);
            if (!item)
                return false;
            item.rowIndex = y;
            slots[y] = item;
        }
        rowSlots = slots;
        return true;
    }

    function syncRows(force) {
        if (!ensureRowSlots())
            return false;
        const restyle = force === true;
        for (let y = 0; y < rows; y++) {
            const slot = rowSlots[y];
            slot.rowIndex = y;
            slot.applyRuns(lineStore[y] ?? [], restyle);
        }
        return true;
    }

    function resetScrollState() {
        scrollInFlight = false;
        pendingScroll = 0;
        wheelRemainder = 0;
    }

    function queueScroll(lines) {
        if (lines === 0 || sessionId === "")
            return;
        if (scrollInFlight) {
            pendingScroll += lines;
            return;
        }
        sendScroll(lines);
    }

    function sendScroll(lines) {
        const life = term.life;
        const sid = sessionId;
        scrollInFlight = true;
        transport.call("terminal.scroll", {
            "id": sid,
            "lines": lines
        }, () => {
            if (!life.alive || sid !== term.sessionId)
                return;
            scrollInFlight = false;
            if (pendingScroll === 0)
                return;
            const next = pendingScroll;
            pendingScroll = 0;
            sendScroll(next);
        });
    }

    function open() {
        const life = term.life;
        const openCols = fitCols;
        const openRows = fitRows;
        const openTerminal = SettingsData.terminal;
        transport.call("terminal.open", {
            "cwd": directory,
            "cols": openCols,
            "rows": openRows,
            "cellWidth": Math.round(cellWidth),
            "cellHeight": cellHeight,
            "terminal": openTerminal
        }, result => {
            if (!life.alive) {
                if (!result.error)
                    transport.call("terminal.close", {
                        "id": result.id
                    }, null);
                return;
            }
            if (result.error) {
                term.failed(result);
                term.exited();
                return;
            }
            term.lastFrameSeq = 0;
            term.needsSync = false;
            term.forceSync = false;
            term.needsResize = false;
            term.resetScrollState();
            term.sessionId = result.id;
            term.topic = result.topic;
            term.follows = result.follow === true;
            term.colors = result.colors ?? {};
            term.behavior = result.behavior ?? {};
            transport.subscribeTopic(term.topic, term.handleFrame);
            if (term.activeFocus)
                term.request("terminal.focus", {
                    "focused": true
                });
            if (SettingsData.terminal !== openTerminal)
                term.request("terminal.restyle", {
                    "terminal": SettingsData.terminal
                });
            if (term.fitCols !== openCols || term.fitRows !== openRows)
                term.scheduleResize();
        });
    }

    function close() {
        if (sessionId === "")
            return;
        transport.unsubscribeTopic(topic, handleFrame);
        transport.call("terminal.close", {
            "id": sessionId
        }, null);
        resetScrollState();
        sessionId = "";
    }

    function request(method, params) {
        if (sessionId === "")
            return;
        params.id = sessionId;
        transport.call(method, params, null);
    }

    function redraw() {
        request("terminal.resize", {
            "cols": fitCols,
            "rows": fitRows,
            "cellWidth": Math.round(cellWidth),
            "cellHeight": cellHeight
        });
    }

    function follow() {
        if (!follows)
            return;
        request("terminal.cd", {
            "path": directory
        });
    }

    function sendInput(params) {
        if (sessionId === "")
            return;
        if (params.mouse === undefined)
            clearSelection();
        params.seq = seq++;
        request("terminal.input", params);
    }

    function handleFrame(data) {
        if (data.theme) {
            colors = data.theme.colors ?? {};
            behavior = data.theme.behavior ?? {};
            return;
        }
        if (data.exited) {
            transport.unsubscribeTopic(topic, handleFrame);
            resetScrollState();
            sessionId = "";
            searching = false;
            matches = [];
            exited();
            return;
        }
        if (data.seq !== undefined && data.seq > 0) {
            if (data.seq <= lastFrameSeq)
                return;
            lastFrameSeq = data.seq;
        }
        scrollback = data.scrollback ?? 0;
        if (data.scroll !== scrolled) {
            scrolled = data.scroll;
            scrollRecent = true;
            scrollFade.restart();
            clearSelection();
        }
        const nextMatches = data.matches ?? [];
        if (nextMatches.length > 0 || matches.length > 0)
            matches = nextMatches;
        const sizeChanged = data.rows !== rows || data.cols !== cols;
        if (sizeChanged) {
            clearSelection();
            const sameRows = data.rows === rows;
            lineStore = Array.from({
                "length": data.rows
            }, () => []);
            if (!sameRows)
                rowSlots = [];
            cols = data.cols;
            rows = data.rows;
            pointer.lastLinkCell = -1;
            if (!visible || !syncRows(true)) {
                needsSync = true;
                forceSync = true;
            }
        }
        const shift = !sizeChanged ? (data.shift ?? 0) : 0;
        const hoveredRow = pointer.lastLinkCtrl && cols > 0 ? Math.floor(pointer.lastLinkCell / cols) : -1;
        let selectionTouched = false;
        let canUpdateRows = visible && ensureRowSlots();
        if (shift !== 0 && Math.abs(shift) < lineStore.length) {
            const count = lineStore.length;
            const nextStore = new Array(count);
            for (let y = 0; y < count; y++) {
                const src = y + shift;
                nextStore[y] = src >= 0 && src < count ? lineStore[src] : [];
            }
            lineStore = nextStore;
            pointer.lastLinkCell = -1;
            if (selStart !== null)
                selectionTouched = true;
            if (canUpdateRows) {
                const rotated = new Array(count);
                for (let y = 0; y < count; y++)
                    rotated[y] = rowSlots[(y + shift + count) % count];
                rowSlots = rotated;
                for (let y = 0; y < count; y++)
                    rowSlots[y].rowIndex = y;
            } else {
                needsSync = true;
            }
        }
        const lines = data.lines ?? [];
        for (const line of lines) {
            if (line.y < 0 || line.y >= lineStore.length)
                continue;
            lineStore[line.y] = line.runs;
            if (line.y === hoveredRow)
                pointer.lastLinkCell = -1;
            if (selStart !== null && selEnd !== null && line.y >= selStart.y && line.y <= selEnd.y)
                selectionTouched = true;
            if (canUpdateRows)
                rowSlots[line.y].applyRuns(line.runs, false);
            else
                needsSync = true;
        }
        if (selectionTouched)
            selectionVersion++;
        updateImages(data);
        if (data.clipboard !== undefined)
            Quickshell.clipboardText = data.clipboard;
        if (data.bell)
            ring();
        const nextCursor = data.cursor;
        if (nextCursor && (nextCursor.x !== cursor.x || nextCursor.y !== cursor.y || nextCursor.visible !== cursor.visible || nextCursor.shape !== cursor.shape || nextCursor.blink !== cursor.blink))
            cursor = nextCursor;
        mouse = data.mouse ?? 0;
    }

    function updateImages(data) {
        if (data.images?.length || data.dropped?.length) {
            const next = Object.assign({}, images);
            for (const image of data.images ?? [])
                next[image.id] = image.src;
            for (const id of data.dropped ?? [])
                delete next[id];
            images = next;
        }
        if (data.placements !== undefined)
            placements = data.placements;
    }

    function linkAt(cell) {
        for (const run of lineStore[cell.y] ?? []) {
            if (run.l && cell.x >= run.x && cell.x < run.x + run.w)
                return run.l;
        }
        const cells = rowCells(cell.y);
        let probe = "";
        const colOf = [];
        for (let i = 0; i < cells.length; i++) {
            const ch = cells[i] ?? " ";
            if (ch === "")
                continue;
            probe += ch;
            for (let k = 0; k < ch.length; k++)
                colOf.push(i);
        }
        const pattern = /(https?|ftp|file):\/\/[^\s<>"'`]+/g;
        let match;
        while ((match = pattern.exec(probe)) !== null) {
            const clean = match[0].replace(/[.,;:!?)\]}]+$/, "");
            if (clean === "")
                continue;
            const startCol = colOf[match.index];
            const endIdx = match.index + clean.length;
            const endCol = endIdx < colOf.length ? colOf[endIdx] : cells.length;
            if (cell.x >= startCol && cell.x < endCol)
                return clean;
        }
        return "";
    }

    function openLink(url) {
        if (/^(https?|ftp|file|mailto):/i.test(url))
            DuxFilesService.openUri(url);
    }

    function rowCells(y) {
        const cells = Array.from({
            "length": cols
        }, () => " ");
        for (const run of lineStore[y] ?? []) {
            if (/^[\x00-\x7f]*$/.test(run.t)) {
                for (let i = 0; i < run.w; i++)
                    cells[run.x + i] = run.t[i];
                continue;
            }
            cells[run.x] = run.t;
            for (let i = 1; i < run.w; i++)
                cells[run.x + i] = "";
        }
        return cells;
    }

    function isWordCell(text) {
        switch (true) {
        case text === "" || /^\s$/.test(text):
            return false;
        case !!behavior.wordDelims:
            return !behavior.wordDelims.includes(text);
        case !!behavior.wordChars:
            return /^\w$/.test(text) || text.charCodeAt(0) > 127 || behavior.wordChars.includes(text);
        }
        return /^[\w@\-.\/~?&=%+#]$/.test(text);
    }

    function select(from, to) {
        const forward = from.y < to.y || (from.y === to.y && from.x <= to.x);
        selStart = forward ? from : to;
        selEnd = forward ? to : from;
    }

    function clearSelection() {
        if (selStart === null && selAnchor === null)
            return;
        selStart = null;
        selEnd = null;
        selAnchor = null;
    }

    function selectWord(cell) {
        const cells = rowCells(cell.y);
        let first = cell.x;
        let last = cell.x;
        if (isWordCell(cells[cell.x])) {
            while (first > 0 && isWordCell(cells[first - 1]))
                first--;
            while (last < cols - 1 && isWordCell(cells[last + 1]))
                last++;
        }
        selAnchor = Qt.point(first, cell.y);
        select(selAnchor, Qt.point(last, cell.y));
    }

    function selectLine(cell) {
        selAnchor = Qt.point(0, cell.y);
        select(selAnchor, Qt.point(cols - 1, cell.y));
    }

    function pressSelection(cell) {
        const now = Date.now();
        const index = cell.y * cols + cell.x;
        clicks = now - lastPress < Qt.styleHints.mouseDoubleClickInterval && index === lastPressCell ? clicks % 3 + 1 : 1;
        lastPress = now;
        lastPressCell = index;
        switch (clicks) {
        case 2:
            selectWord(cell);
            return;
        case 3:
            selectLine(cell);
            return;
        }
        clearSelection();
        selAnchor = cell;
    }

    function dragSelection(cell) {
        if (selAnchor !== null)
            select(selAnchor, cell);
    }

    function selectAll() {
        if (cols <= 0 || rows <= 0)
            return;
        selAnchor = Qt.point(0, 0);
        select(selAnchor, Qt.point(cols - 1, rows - 1));
        rememberSelection();
    }

    function extendSelection(cell) {
        if (selStart === null)
            return;
        const index = point => point.y * cols + point.x;
        const nearStart = Math.abs(index(cell) - index(selStart)) < Math.abs(index(cell) - index(selEnd));
        selAnchor = nearStart ? selEnd : selStart;
        select(selAnchor, cell);
        rememberSelection();
    }

    function rememberSelection() {
        const text = selectedText();
        if (text !== "")
            primaryText = text;
    }

    function pasteText(text) {
        if (text)
            sendInput({
                "text": text,
                "paste": true
            });
    }

    function clickAction(kind, cell, point) {
        switch (kind) {
        case "menu":
            clickMenu.openAt(point.x, point.y);
            break;
        case "extend":
            extendSelection(cell);
            break;
        case "paste":
            runAction("paste");
            break;
        case "primaryPaste":
            pasteText(primaryText);
            break;
        case "copy":
            copySelection();
            break;
        case "copyOrPaste":
            if (selStart !== null)
                copySelection();
            else
                runAction("paste");
            break;
        }
    }

    function selectedText() {
        if (selStart === null)
            return "";
        const lines = [];
        for (let y = selStart.y; y <= selEnd.y; y++) {
            const from = y === selStart.y ? selStart.x : 0;
            const to = y === selEnd.y ? selEnd.x : cols - 1;
            lines.push(rowCells(y).slice(from, to + 1).join("").replace(/\s+$/, ""));
        }
        return lines.join("\n");
    }

    function copySelection() {
        const text = selectedText();
        if (text !== "")
            Quickshell.clipboardText = text;
    }

    function cellAt(point) {
        return Qt.point(Math.max(0, Math.min(cols - 1, Math.floor(point.x / cellWidth))), Math.max(0, Math.min(rows - 1, Math.floor(point.y / cellHeight))));
    }

    function buttonName(button) {
        switch (button) {
        case Qt.LeftButton:
            return "left";
        case Qt.MiddleButton:
            return "middle";
        case Qt.RightButton:
            return "right";
        }
        return "none";
    }

    function heldButton(buttons) {
        if (buttons & Qt.LeftButton)
            return "left";
        if (buttons & Qt.MiddleButton)
            return "middle";
        return buttons & Qt.RightButton ? "right" : "none";
    }

    function reportMouse(kind, cell, button, modifiers) {
        sendInput({
            "mouse": kind,
            "x": cell.x,
            "y": cell.y,
            "button": button,
            "mods": modifierMask(modifiers)
        });
    }

    function keyName(key) {
        switch (key) {
        case Qt.Key_Up:
            return "up";
        case Qt.Key_Down:
            return "down";
        case Qt.Key_Left:
            return "left";
        case Qt.Key_Right:
            return "right";
        case Qt.Key_Home:
            return "home";
        case Qt.Key_End:
            return "end";
        case Qt.Key_Insert:
            return "insert";
        case Qt.Key_Delete:
            return "delete";
        case Qt.Key_PageUp:
            return "pageUp";
        case Qt.Key_PageDown:
            return "pageDown";
        case Qt.Key_Return:
        case Qt.Key_Enter:
            return "enter";
        case Qt.Key_Tab:
        case Qt.Key_Backtab:
            return "tab";
        case Qt.Key_Backspace:
            return "backspace";
        case Qt.Key_Escape:
            return "escape";
        case Qt.Key_Space:
            return "space";
        }
        if (key >= Qt.Key_F1 && key <= Qt.Key_F12)
            return "f" + (key - Qt.Key_F1 + 1);
        return "";
    }

    function controlText(key) {
        switch (key) {
        case Qt.Key_BracketLeft:
            return "\x1b";
        case Qt.Key_Backslash:
            return "\x1c";
        case Qt.Key_BracketRight:
            return "\x1d";
        }
        if (key >= Qt.Key_A && key <= Qt.Key_Z)
            return String.fromCharCode(key - Qt.Key_A + 1);
        return "";
    }

    function modifierMask(modifiers) {
        return ((modifiers & Qt.ShiftModifier) ? 1 : 0) | ((modifiers & Qt.AltModifier) ? 2 : 0) | ((modifiers & Qt.ControlModifier) ? 4 : 0);
    }

    function setZoom(value) {
        SessionData.terminalZoom = Math.max(FilesMetrics.terminalMinZoom, Math.min(FilesMetrics.terminalMaxZoom, value));
    }

    function chordKey(key) {
        switch (true) {
        case key >= Qt.Key_A && key <= Qt.Key_Z:
            return String.fromCharCode(97 + key - Qt.Key_A);
        case key >= Qt.Key_0 && key <= Qt.Key_9:
            return String(key - Qt.Key_0);
        case key === Qt.Key_Plus || key === Qt.Key_Equal:
            return "plus";
        case key === Qt.Key_Minus || key === Qt.Key_Underscore:
            return "minus";
        }
        return keyName(key).toLowerCase();
    }

    function chordOf(event) {
        const key = chordKey(event.key);
        if (key === "")
            return "";
        const mods = event.modifiers;
        return [(mods & Qt.ControlModifier) ? "ctrl+" : "", (mods & Qt.AltModifier) ? "alt+" : "", (mods & Qt.ShiftModifier) ? "shift+" : "", (mods & Qt.MetaModifier) ? "super+" : "", key].join("");
    }

    function actionFor(chord) {
        const defaults = {
            "copy": ["ctrl+shift+c"],
            "paste": ["ctrl+shift+v"],
            "zoomIn": ["ctrl+shift+plus"],
            "zoomOut": ["ctrl+shift+minus"],
            "zoomReset": ["ctrl+shift+backspace"],
            "search": ["ctrl+shift+f"]
        };
        const custom = behavior.keys ?? {};
        for (const action of Object.keys(defaults)) {
            if (defaults[action].includes(chord) || (custom[action] ?? []).includes(chord))
                return action;
        }
        return "";
    }

    function runAction(action, chord) {
        switch (action) {
        case "copy":
            if (selStart === null && chord !== "ctrl+shift+c")
                return false;
            copySelection();
            return true;
        case "paste":
            pasteText(Quickshell.clipboardText);
            return true;
        case "zoomIn":
            setZoom(SessionData.terminalZoom + 1);
            return true;
        case "zoomOut":
            setZoom(SessionData.terminalZoom - 1);
            return true;
        case "zoomReset":
            setZoom(0);
            return true;
        case "search":
            openSearch();
            return true;
        }
        return false;
    }

    function ring() {
        if (bellFeatures.includes("visual"))
            bellFade.restart();
        rang(bellFeatures);
    }

    function openSearch() {
        searching = true;
        searchField.forceActiveFocus();
        searchField.selectAll();
        if (searchField.text !== "")
            runSearch(0);
    }

    function closeSearch() {
        if (!searching)
            return;
        searchDebounce.stop();
        searchSeq++;
        searching = false;
        matches = [];
        matchCount = 0;
        matchIndex = 0;
        request("terminal.search", {
            "query": ""
        });
        forceActiveFocus();
    }

    function runSearch(step) {
        searchDebounce.stop();
        if (sessionId === "" || !searching)
            return;
        const life = term.life;
        const ticket = ++searchSeq;
        transport.call("terminal.search", {
            "id": sessionId,
            "query": searchField.text,
            "step": step
        }, result => {
            if (!life.alive || ticket !== term.searchSeq || result.error)
                return;
            term.matchCount = result.count ?? 0;
            term.matchIndex = result.index ?? 0;
        });
    }

    function handleKey(event) {
        const chord = chordOf(event);
        if (runAction(actionFor(chord), chord))
            return;
        const mods = modifierMask(event.modifiers);
        const name = keyName(event.key);
        if (name !== "") {
            sendInput({
                "key": name,
                "mods": mods
            });
            return;
        }
        if ((mods & 5) === 5)
            return;
        const text = (mods & 4) ? controlText(event.key) : event.text;
        if (text === "")
            return;
        sendInput({
            "text": text,
            "mods": mods
        });
    }

    function isDockToggle(event) {
        return event.key === Qt.Key_F12 && (event.modifiers & (Qt.ShiftModifier | Qt.ControlModifier | Qt.AltModifier | Qt.MetaModifier)) === 0;
    }

    Keys.onShortcutOverride: event => event.accepted = !isDockToggle(event)
    Keys.onPressed: event => {
        if (isDockToggle(event))
            return;
        handleKey(event);
        event.accepted = true;
    }

    function glyphKind(text) {
        if (!text)
            return 0;
        const code = text.charCodeAt(0);
        if (code < 0x2500 || code > 0x28ff)
            return 0;
        switch (true) {
        case code <= 0x259f:
            return 1;
        case code >= 0x2800:
            return 2;
        }
        return 0;
    }

    function isFixedWidth(probe) {
        return probe.font.family !== "" && Math.abs(probe.advanceWidth("M") - probe.advanceWidth("i")) < 0.01;
    }

    FontMetrics {
        id: configured

        font.family: term.behavior.fontFamily ?? ""
        font.pixelSize: Theme.fontSizeMedium
    }

    FontMetrics {
        id: themed

        font.family: Theme.monoFontFamily
        font.pixelSize: Theme.fontSizeMedium
    }

    FontMetrics {
        id: metrics

        font.family: term.isFixedWidth(configured) ? configured.font.family : term.isFixedWidth(themed) ? themed.font.family : "monospace"
        font.pixelSize: term.baseFontSize + SessionData.terminalZoom
    }

    TextMetrics {
        id: boxInk

        font: metrics.font
        text: "\u2503"
    }

    TextMetrics {
        id: brailleInk

        font: metrics.font
        text: "\u28ff"
    }

    TextMetrics {
        id: brailleDot

        font: metrics.font
        text: "\u2840"
    }

    TextMetrics {
        id: glyph

        font: metrics.font
        text: "M"
    }

    Timer {
        id: scrollFade

        interval: Theme.scrollbarHideDelay
        onTriggered: term.scrollRecent = false
    }

    Timer {
        id: resizeDebounce

        interval: FilesMetrics.terminalResizeDelay
        onTriggered: term.redraw()
    }

    Timer {
        id: searchDebounce

        interval: FilesMetrics.terminalSearchDelay
        onTriggered: term.runSearch(0)
    }

    Connections {
        target: term.transport

        function onConnectedChanged() {
            if (term.transport.connected || term.sessionId === "")
                return;
            term.transport.unsubscribeTopic(term.topic, term.handleFrame);
            term.resetScrollState();
            term.sessionId = "";
            term.exited();
        }
    }

    DMenu {
        id: clickMenu

        onClosed: term.forceActiveFocus()

        DMenuItem {
            text: FileActions.label("copy")
            iconName: FileActions.icon("copy")
            enabled: term.selStart !== null
            onClicked: {
                clickMenu.close();
                term.copySelection();
            }
        }

        DMenuItem {
            text: FileActions.label("paste")
            iconName: FileActions.icon("paste")
            onClicked: {
                clickMenu.close();
                term.runAction("paste");
            }
        }

        DMenuItem {
            text: FileActions.label("selectAll")
            iconName: FileActions.icon("selectAll")
            onClicked: {
                clickMenu.close();
                term.selectAll();
            }
        }
    }

    Connections {
        target: SettingsData

        function onTerminalChanged() {
            term.request("terminal.restyle", {
                "terminal": SettingsData.terminal
            });
        }
    }

    TapHandler {
        onPressedChanged: {
            if (pressed)
                term.forceActiveFocus();
        }
    }

    Item {
        id: searchKeys

        Keys.onPressed: event => {
            switch (event.key) {
            case Qt.Key_Escape:
                term.closeSearch();
                event.accepted = true;
                return;
            case Qt.Key_Return:
            case Qt.Key_Enter:
                term.runSearch((event.modifiers & Qt.ShiftModifier) ? 1 : -1);
                event.accepted = true;
                return;
            }
            if (term.actionFor(term.chordOf(event)) !== "search")
                return;
            searchField.selectAll();
            event.accepted = true;
        }
    }

    Rectangle {
        id: bellFlash

        anchors.fill: parent
        z: 1
        radius: term.radius
        color: term.ink
        opacity: 0
        visible: opacity > 0

        NumberAnimation {
            id: bellFade

            target: bellFlash
            property: "opacity"
            from: Theme.pendingOpacity / 2
            to: 0
            duration: Theme.shortDuration
        }
    }

    Rectangle {
        id: searchBar

        visible: term.searching
        z: 1
        anchors.top: parent.top
        anchors.right: parent.right
        anchors.margins: Theme.spacingS
        width: searchRow.implicitWidth + Theme.spacingS * 2
        height: searchRow.implicitHeight + Theme.spacingS * 2
        radius: Theme.cornerRadiusS
        color: Theme.cardSurface
        border.width: Theme.outlineWidth
        border.color: Theme.outlineVariant

        Row {
            id: searchRow

            anchors.centerIn: parent
            spacing: Theme.spacingXS

            DTextField {
                id: searchField

                width: FilesMetrics.terminalSearchWidth
                anchors.verticalCenter: parent.verticalCenter
                placeholderText: I18n.tr("Search", "placeholder of the terminal scrollback search field")
                keyForwardTargets: [searchKeys]
                onTextEdited: searchDebounce.restart()
            }

            StyledText {
                visible: term.searchQuery !== ""
                anchors.verticalCenter: parent.verticalCenter
                text: term.matchCount > 0 ? I18n.tr("%1 of %2", "position of the current match among all terminal search matches").arg(term.matchIndex).arg(term.matchCount) : I18n.tr("No results", "search results header when nothing matched")
                color: term.matchCount > 0 ? Theme.surfaceVariantText : Theme.error
                font.pixelSize: Theme.fontSizeSmall
            }

            DIconButton {
                anchors.verticalCenter: parent.verticalCenter
                iconName: "keyboard_arrow_up"
                enabled: term.matchCount > 0
                tooltipText: I18n.tr("Previous match", "terminal search button moving to the match above")
                onClicked: term.runSearch(-1)
            }

            DIconButton {
                anchors.verticalCenter: parent.verticalCenter
                iconName: "keyboard_arrow_down"
                enabled: term.matchCount > 0
                tooltipText: I18n.tr("Next match", "terminal search button moving to the match below")
                onClicked: term.runSearch(1)
            }

            DIconButton {
                anchors.verticalCenter: parent.verticalCenter
                iconName: "close"
                tooltipText: I18n.tr("Close", "dialog button closing the dialog")
                onClicked: term.closeSearch()
            }
        }
    }

    Item {
        id: scrollTrack

        readonly property real total: term.scrollback + term.rows
        readonly property real thumbHeight: Math.min(height, Math.max(Theme.scrollbarThickness * 4, height * term.rows / total))
        readonly property real travel: height - thumbHeight

        visible: term.scrollable
        z: 1
        anchors.top: parent.top
        anchors.bottom: parent.bottom
        anchors.right: parent.right
        width: FilesMetrics.terminalPadding

        Rectangle {
            x: (parent.width - width) / 2
            y: scrollTrack.travel * (1 - term.scrolled / Math.max(1, term.scrollback))
            width: Math.min(Theme.scrollbarThickness, parent.width)
            height: scrollTrack.thumbHeight
            radius: width / 2
            color: scrollArea.pressed ? Theme.primary : Theme.outline
            opacity: scrollArea.pressed || scrollArea.containsMouse || term.scrollRecent ? 1 : 0

            Behavior on opacity {
                NumberAnimation {
                    duration: Theme.shortDuration
                }
            }
        }

        MouseArea {
            id: scrollArea

            property real pressY: 0
            property real sent: 0
            property real startScrolled: 0
            property bool dragging: false

            anchors.fill: parent
            hoverEnabled: true
            onPressed: event => {
                const thumbY = scrollTrack.travel * (1 - term.scrolled / Math.max(1, term.scrollback));
                dragging = event.y >= thumbY && event.y <= thumbY + scrollTrack.thumbHeight;
                pressY = event.y;
                startScrolled = term.scrolled;
                sent = term.scrolled;
                if (dragging)
                    return;
                term.queueScroll(event.y < thumbY ? term.rows : -term.rows);
            }
            onPositionChanged: event => {
                if (!pressed || !dragging || scrollTrack.travel <= 0)
                    return;
                const target = Math.round(Math.max(0, Math.min(term.scrollback, startScrolled - (event.y - pressY) * term.scrollback / scrollTrack.travel)));
                if (target === sent)
                    return;
                term.queueScroll(target - sent);
                sent = target;
            }
        }
    }

    WheelHandler {
        acceptedDevices: PointerDevice.Mouse | PointerDevice.TouchPad
        onWheel: event => {
            const isTouchpad = WheelInput.isTouchpad(event);
            const touchpadPx = isTouchpad ? (event.pixelDelta.y !== 0 ? event.pixelDelta.y : event.angleDelta.y / 8) * Scroll.touchpadSpeed : 0;
            if (term.mouse > 0 && !(event.modifiers & Qt.ShiftModifier)) {
                const delta = isTouchpad ? touchpadPx / Math.max(1, term.cellHeight * term.wheelLines) : event.angleDelta.y / WheelInput.NOTCH_ANGLE;
                const next = WheelInput.accumulateSteps(term.wheelRemainder, delta, 1);
                term.wheelRemainder = next.distance;
                if (next.steps === 0)
                    return;
                const cell = term.cellAt(screen.mapFromItem(term, event.x, event.y));
                const count = Math.min(Math.abs(next.steps), FilesMetrics.terminalWheelLines * 3);
                for (let i = 0; i < count; i++)
                    term.reportMouse("wheel", cell, next.steps > 0 ? "wheelUp" : "wheelDown", event.modifiers);
                return;
            }
            const delta = isTouchpad ? touchpadPx / Math.max(1, term.cellHeight) : event.angleDelta.y / WheelInput.NOTCH_ANGLE * term.wheelLines;
            const next = WheelInput.accumulateSteps(term.wheelRemainder, delta, 1);
            term.wheelRemainder = next.distance;
            if (next.steps !== 0)
                term.queueScroll(next.steps);
        }
    }

    component UnderlineMark: Item {
        id: mark

        required property int style
        required property color tint
        readonly property real thickness: Math.max(1, Math.round(term.cellHeight / 16))
        readonly property real amplitude: thickness
        readonly property real lineY: height - thickness * 2 - (style === 3 ? amplitude : 0)

        function wave() {
            const points = [];
            const steps = Math.max(2, Math.ceil(width / 2));
            for (let i = 0; i <= steps; i++)
                points.push(Qt.point(i * width / steps, lineY + amplitude * Math.sin(2 * Math.PI * i / steps * Math.max(1, Math.round(width / term.cellWidth)))));
            return points;
        }

        Rectangle {
            visible: mark.style === 1 || mark.style === 2
            width: mark.width
            height: mark.thickness
            y: mark.lineY
            color: mark.tint
        }

        Rectangle {
            visible: mark.style === 2
            width: mark.width
            height: mark.thickness
            y: mark.lineY - mark.thickness * 2
            color: mark.tint
        }

        Repeater {
            model: mark.style === 4 || mark.style === 5 ? Math.ceil(mark.width / (mark.thickness * (mark.style === 4 ? 2 : 5))) : 0

            Rectangle {
                required property int index

                x: index * mark.thickness * (mark.style === 4 ? 2 : 5)
                y: mark.lineY
                width: mark.style === 4 ? mark.thickness : mark.thickness * 3
                height: mark.thickness
                color: mark.tint
            }
        }

        Shape {
            visible: mark.style === 3
            anchors.fill: parent

            ShapePath {
                strokeColor: mark.tint
                strokeWidth: mark.thickness
                fillColor: "transparent"

                PathPolyline {
                    path: mark.style === 3 ? mark.wave() : []
                }
            }
        }
    }

    component RunText: Text {
        property int styleKey: 0
        property string colorKey: ""
        property int glyph: 0
        property var stretch: null

        readonly property rect glyphBounds: glyph === 2 ? brailleInk.tightBoundingRect : boxInk.tightBoundingRect
        readonly property real inkCenter: glyph === 0 ? height / 2 : baselineOffset + glyphBounds.y + glyphBounds.height / 2

        z: 1
        textFormat: Text.PlainText
        font.family: metrics.font.family
        font.pixelSize: metrics.font.pixelSize
        y: term.cellHeight / 2 - inkCenter
    }

    Component {
        id: runTextComponent

        RunText {}
    }

    Component {
        id: runBgComponent

        Rectangle {
            z: 0
            height: term.cellHeight
        }
    }

    Component {
        id: runScaleComponent

        Scale {
            required property var owner

            origin.y: owner.inkCenter
        }
    }

    Component {
        id: underlineComponent

        UnderlineMark {
            z: 2
            height: term.cellHeight
        }
    }

    function trimSlotPool(pool, used, softCap, forceTrim) {
        for (let i = used; i < pool.length; i++)
            pool[i].visible = false;
        if (!forceTrim && !(pool.length > softCap && used * 4 <= softCap))
            return;
        const limit = forceTrim ? used : softCap;
        while (pool.length > limit)
            pool.pop().destroy();
    }

    component PlacedImage: Image {
        required property var modelData

        x: modelData.x * term.cellWidth + (modelData.ox ?? 0)
        y: modelData.y * term.cellHeight + (modelData.oy ?? 0)
        width: modelData.w * term.cellWidth
        height: modelData.h * term.cellHeight
        source: term.images[modelData.i] ?? ""
        sourceClipRect: Qt.rect(modelData.sx, modelData.sy, modelData.sw, modelData.sh)
        fillMode: Image.Stretch
        asynchronous: true
    }

    Item {
        id: screen

        anchors.fill: parent
        anchors.margins: FilesMetrics.terminalPadding

        Repeater {
            model: term.placements.filter(p => (p.z ?? 0) < 0)

            PlacedImage {}
        }

        Repeater {
            id: rowsRepeater

            model: term.rows

            Item {
                id: line

                required property int index
                property int rowIndex: index
                property var textSlots: []
                property var bgSlots: []
                property var ulSlots: []
                property int usedText: 0
                property int usedBg: 0
                property int usedUl: 0

                y: rowIndex * term.cellHeight
                width: screen.width
                height: term.cellHeight

                Component.onDestruction: {
                    textSlots = [];
                    bgSlots = [];
                    ulSlots = [];
                }

                function trim() {
                    term.trimSlotPool(textSlots, usedText, 64, true);
                    term.trimSlotPool(bgSlots, usedBg, 24, true);
                    term.trimSlotPool(ulSlots, usedUl, 4, true);
                }

                function applyRuns(runs, force) {
                    const cw = term.cellWidth;
                    const defaultFg = term.ink;
                    const defaultBg = term.paper;
                    const faintOpacity = Theme.pendingOpacity;
                    const count = runs.length;
                    let bgUsed = 0;
                    let ulUsed = 0;

                    for (let i = 0; i < count; i++) {
                        const run = runs[i];
                        const text = run.t;
                        const attrs = run.a ?? 0;
                        const inverse = (attrs & 32) !== 0;
                        const underline = run.u ?? 0;
                        const plainUnderline = underline === 1 && !run.uc;
                        const fg = run.f || defaultFg;
                        const bg = run.b || defaultBg;
                        const rx = run.x * cw;
                        const rw = run.w * cw;

                        if (inverse || run.b) {
                            let rect = bgSlots[bgUsed];
                            if (!rect) {
                                rect = runBgComponent.createObject(line);
                                bgSlots.push(rect);
                            }
                            rect.x = rx;
                            rect.width = rw;
                            rect.color = inverse ? fg : bg;
                            rect.visible = true;
                            bgUsed++;
                        }

                        let label = textSlots[i];
                        if (!label) {
                            label = runTextComponent.createObject(line);
                            textSlots.push(label);
                        }
                        const styleKey = (attrs & 23) | (plainUnderline ? 64 : 0);
                        if (label.styleKey !== styleKey) {
                            const diff = label.styleKey ^ styleKey;
                            label.styleKey = styleKey;
                            if (diff & 1)
                                label.font.bold = (styleKey & 1) !== 0;
                            if (diff & 2)
                                label.opacity = (styleKey & 2) !== 0 ? faintOpacity : 1;
                            if (diff & 4)
                                label.font.italic = (styleKey & 4) !== 0;
                            if (diff & 16)
                                label.font.strikeout = (styleKey & 16) !== 0;
                            if (diff & 64)
                                label.font.underline = plainUnderline;
                        }
                        if (force && (styleKey & 2) !== 0)
                            label.opacity = faintOpacity;
                        const labelColor = inverse ? bg : fg;
                        const colorKey = inverse ? "B:" + (run.b || "") : "F:" + (run.f || "");
                        if (force || label.colorKey !== colorKey) {
                            label.colorKey = colorKey;
                            label.color = labelColor;
                        }
                        label.x = rx;
                        label.text = text;
                        const kind = term.glyphKind(text);
                        if (label.glyph !== kind)
                            label.glyph = kind;
                        switch (kind) {
                        case 0:
                            if (label.stretch && label.stretch.yScale !== 1)
                                label.stretch.yScale = 1;
                            break;
                        default:
                            if (!label.stretch) {
                                label.stretch = runScaleComponent.createObject(label, {
                                    "owner": label
                                });
                                label.transform = [label.stretch];
                            }
                            label.stretch.yScale = kind === 2 ? term.brailleStretch : term.boxStretch;
                            break;
                        }
                        label.visible = true;

                        if (underline > 0 && !plainUnderline) {
                            const tint = run.uc || labelColor;
                            let mark = ulSlots[ulUsed];
                            if (!mark) {
                                mark = underlineComponent.createObject(line, {
                                    "style": underline,
                                    "tint": tint
                                });
                                ulSlots.push(mark);
                            }
                            mark.x = rx;
                            mark.width = rw;
                            mark.style = underline;
                            mark.tint = tint;
                            mark.visible = true;
                            ulUsed++;
                        }
                    }

                    usedText = count;
                    usedBg = bgUsed;
                    usedUl = ulUsed;
                    term.trimSlotPool(textSlots, count, 64, false);
                    term.trimSlotPool(bgSlots, bgUsed, 24, false);
                    term.trimSlotPool(ulSlots, ulUsed, 4, false);
                }
            }
        }

        Repeater {
            model: term.placements.filter(p => (p.z ?? 0) >= 0)

            PlacedImage {}
        }

        Repeater {
            model: term.selStart === null || term.selEnd === null ? 0 : term.selEnd.y - term.selStart.y + 1

            Rectangle {
                id: highlight

                required property int index
                readonly property int row: (term.selStart?.y ?? 0) + index
                readonly property int first: index === 0 ? (term.selStart?.x ?? 0) : 0
                readonly property int last: row === term.selEnd?.y ? term.selEnd.x : term.cols - 1

                x: first * term.cellWidth
                y: row * term.cellHeight
                width: (last - first + 1) * term.cellWidth
                height: term.cellHeight
                color: term.customSelection ? term.selectionPaper : Theme.primary
                opacity: term.customSelection ? 1 : Theme.pendingOpacity
                clip: true

                readonly property var runs: term.customSelection && term.selectionVersion >= 0 ? (term.lineStore[highlight.row] ?? []) : []

                Repeater {
                    model: highlight.runs.length

                    Text {
                        id: selectedLabel

                        required property int index
                        readonly property var run: highlight.runs[index] ?? term.emptyRun
                        readonly property int attrs: run.a ?? 0
                        readonly property int kind: term.glyphKind(run.t)
                        readonly property var bounds: kind === 2 ? brailleInk.tightBoundingRect : boxInk.tightBoundingRect
                        readonly property real inkCenter: kind === 0 ? height / 2 : baselineOffset + bounds.y + bounds.height / 2

                        x: run.x * term.cellWidth - highlight.x
                        y: highlight.height / 2 - inkCenter
                        transform: Scale {
                            origin.y: selectedLabel.inkCenter
                            yScale: selectedLabel.kind === 2 ? term.brailleStretch : selectedLabel.kind === 1 ? term.boxStretch : 1
                        }
                        text: run.t
                        textFormat: Text.PlainText
                        color: term.colors.selectionFg ? term.colors.selectionFg : term.colors.selectionBg ? (run.f || term.ink) : term.paper
                        opacity: (attrs & 2) ? Theme.pendingOpacity : 1
                        font.family: metrics.font.family
                        font.pixelSize: metrics.font.pixelSize
                        font.bold: (attrs & 1) !== 0
                        font.italic: (attrs & 4) !== 0
                        font.underline: (run.u ?? 0) === 1 && !run.uc
                        font.strikeout: (attrs & 16) !== 0
                    }
                }
            }
        }

        Repeater {
            model: term.matches

            Rectangle {
                required property var modelData

                x: modelData.x * term.cellWidth
                y: modelData.y * term.cellHeight
                width: modelData.w * term.cellWidth
                height: term.cellHeight
                color: modelData.current ? Theme.warning : Theme.tertiary
                opacity: Theme.pendingOpacity
            }
        }

        MouseArea {
            id: pointer

            property int lastCell: -1
            property int lastLinkCell: -1
            property bool lastLinkCtrl: false
            property bool reporting: false

            anchors.fill: parent
            hoverEnabled: true
            cursorShape: term.linkHover ? Qt.PointingHandCursor : term.mouse > 0 ? Qt.ArrowCursor : Qt.IBeamCursor
            acceptedButtons: Qt.LeftButton | Qt.MiddleButton | Qt.RightButton
            onPressed: event => {
                term.forceActiveFocus();
                const cell = term.cellAt(Qt.point(event.x, event.y));
                lastCell = cell.y * term.cols + cell.x;
                reporting = term.mouse > 0 && !(event.modifiers & Qt.ShiftModifier);
                const link = (event.modifiers & Qt.ControlModifier) && event.button === Qt.LeftButton && !reporting ? term.linkAt(cell) : "";
                if (link !== "") {
                    term.openLink(link);
                    reporting = false;
                    return;
                }
                if (reporting) {
                    term.clearSelection();
                    term.reportMouse("press", cell, term.buttonName(event.button), event.modifiers);
                    return;
                }
                switch (event.button) {
                case Qt.LeftButton:
                    term.pressSelection(cell);
                    return;
                case Qt.RightButton:
                    term.clickAction(term.rightClick, cell, pointer.mapToItem(term, event.x, event.y));
                    return;
                case Qt.MiddleButton:
                    term.clickAction(term.middleClick, cell, pointer.mapToItem(term, event.x, event.y));
                    return;
                }
            }
            onReleased: event => {
                if (reporting) {
                    term.reportMouse("release", term.cellAt(Qt.point(event.x, event.y)), term.buttonName(event.button), event.modifiers);
                    return;
                }
                if (event.button !== Qt.LeftButton)
                    return;
                term.rememberSelection();
                if (term.behavior.copyOnSelect)
                    term.copySelection();
            }
            onExited: {
                term.linkHover = false;
                lastLinkCell = -1;
                lastLinkCtrl = false;
            }
            onPositionChanged: event => {
                const cell = term.cellAt(Qt.point(event.x, event.y));
                const index = cell.y * term.cols + cell.x;
                const ctrlLink = (event.modifiers & Qt.ControlModifier) !== 0 && !(term.mouse > 0 && !(event.modifiers & Qt.ShiftModifier));
                switch (true) {
                case !ctrlLink:
                    if (term.linkHover)
                        term.linkHover = false;
                    lastLinkCell = -1;
                    lastLinkCtrl = false;
                    break;
                case index !== lastLinkCell || !lastLinkCtrl:
                    term.linkHover = term.linkAt(cell) !== "";
                    lastLinkCell = index;
                    lastLinkCtrl = true;
                    break;
                }
                if (index === lastCell)
                    return;
                if (pressedButtons === 0) {
                    if (term.mouse < 3 || (event.modifiers & Qt.ShiftModifier))
                        return;
                    lastCell = index;
                    term.reportMouse("move", cell, "none", event.modifiers);
                    return;
                }
                lastCell = index;
                if (!reporting) {
                    if (pressedButtons & Qt.LeftButton)
                        term.dragSelection(cell);
                    return;
                }
                if (term.mouse >= 2)
                    term.reportMouse("move", cell, term.heldButton(pressedButtons), event.modifiers);
            }
        }

        Rectangle {
            readonly property bool hollow: !term.activeFocus
            readonly property string shape: hollow ? "block" : term.cursorShape

            visible: term.cursor.visible && term.sessionId !== "" && term.blinkVisible
            x: term.cursor.x * term.cellWidth
            y: term.cursor.y * term.cellHeight + (shape === "underline" ? term.cellHeight - height : 0)
            width: shape === "bar" ? Theme.outlineWidthFocused : term.cellWidth
            height: shape === "underline" ? Theme.outlineWidthFocused : term.cellHeight
            color: hollow ? "transparent" : term.cursorColor
            opacity: shape === "block" ? Theme.pendingOpacity : 1
            border.width: shape === "block" ? Theme.outlineWidthFocused : 0
            border.color: term.cursorColor
        }

        Timer {
            id: blinkTimer

            interval: FilesMetrics.terminalBlinkInterval
            repeat: true
            running: term.visible && term.cursorBlinks && term.activeFocus && term.cursor.visible
            onTriggered: term.blinkVisible = !term.blinkVisible
            onRunningChanged: term.blinkVisible = true
        }
    }
}
