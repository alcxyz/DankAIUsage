import QtQuick
import Quickshell.Io
import qs.Common
import qs.Widgets
import qs.Modules.Plugins
import qs.DCommon.Widgets

PluginSettings {
    id: root

    pluginId: "dankAIUsage"

    readonly property var barLabelOptions: [
        { label: "None", value: "none" },
        { label: "Quota tag", value: "tag" },
        { label: "Reset time", value: "time" },
        { label: "Percent", value: "percent" }
    ]

    readonly property var heatmapPaletteOptions: [
        { label: "Green to red", value: "fixed" },
        { label: "Theme colors", value: "theme" }
    ]

    readonly property var heatmapBasisOptions: [
        { label: "Usage", value: "usage" },
        { label: "Pace", value: "pace" }
    ]

    readonly property var providerOrderOptions: [
        { label: "Codex first", value: "codex" },
        { label: "Claude first", value: "claude" }
    ]

    property var barClaudeWeeklyOverrides: ({})
    property bool barShowClaudeWeeklyValue: true
    property var cachedClaudeWeeklyChoices: []
    property bool claudeFiveHourReported: false
    property var codexResetStatus: ({ armed: false, stateKnown: false, message: "Checking reset control..." })
    property bool codexResetReady: false
    property string _codexResetOutput: ""
    property string _codexResetAction: ""

    function runCodexReset(action) {
        if (codexResetProcess.running) return
        _codexResetOutput = ""
        _codexResetAction = action
        var refreshInterval = Number(root.loadValue("refreshInterval", 300))
        if (!isFinite(refreshInterval) || refreshInterval <= 0) refreshInterval = 300
        codexResetProcess.command = [
            "dankaiusage", "codex-reset", action,
            "--refresh-interval", "" + refreshInterval
        ]
        codexResetProcess.running = true
    }

    function codexResetDetailText() {
        var message = codexResetStatus.message || "Automatic Codex reset is off"
        if (codexResetStatus.error) message += "\n" + codexResetStatus.error
        if (codexResetStatus.armed && codexResetStatus.expiresAt)
            message = (codexResetStatus.title || "Usage reset") + " · expires "
                    + new Date(codexResetStatus.expiresAt).toLocaleString(Qt.locale(), Locale.ShortFormat)
                    + "\n" + message
        return message
    }

    function codexExpiryGuardDetailText() {
        var message = codexResetStatus.expiryGuardMessage || "Using resets before they expire is off"
        if (codexResetStatus.expiryGuardUnresolved === true && codexResetStatus.expiryGuardLastAttemptAt
                && codexResetStatus.expiryGuardCreditId !== codexResetStatus.expiryGuardNextCreditId)
            message = "Last attempt (" + (codexResetStatus.expiryGuardTitle || "Usage reset") + ", "
                    + new Date(codexResetStatus.expiryGuardLastAttemptAt).toLocaleString(Qt.locale(), Locale.ShortFormat)
                    + "): " + message
        if (codexResetStatus.expiryGuardError) message += "\n" + codexResetStatus.expiryGuardError
        if (codexResetStatus.expiryGuard === true && codexResetStatus.expiryGuardNextExpiresAt)
            message = (codexResetStatus.expiryGuardNextTitle || "Usage reset") + " · expires "
                    + new Date(codexResetStatus.expiryGuardNextExpiresAt).toLocaleString(Qt.locale(), Locale.ShortFormat)
                    + "\n" + message
        return message
    }

    Process {
        id: codexResetProcess

        running: false
        stdout: SplitParser {
            onRead: data => { root._codexResetOutput += data + "\n" }
        }
        onExited: (exitCode, exitStatus) => {
            var parsed = false
            try {
                var status = JSON.parse(root._codexResetOutput.trim())
                if (typeof status.armed !== "boolean") throw new Error("Invalid reset status")
                if (status.stateKnown === false) {
                    status.armed = root.codexResetStatus.armed
                    status.expiryGuard = root.codexResetStatus.expiryGuard
                }
                root.codexResetStatus = status
                root.codexResetReady = status.stateKnown === true
                parsed = true
            } catch (e) {
                root.codexResetReady = false
                root.codexResetStatus = {
                    armed: root.codexResetStatus.armed,
                    expiryGuard: root.codexResetStatus.expiryGuard,
                    stateKnown: false,
                    message: "Reset status unavailable. Check the helper version and retry."
                }
            }
            if (parsed && root._codexResetAction !== "status"
                    && root.pluginService && root.pluginService.savePluginState)
                root.pluginService.savePluginState(root.pluginId, "codexResetRevision", Date.now())
        }
    }

    Timer {
        interval: 5000
        repeat: true
        running: root.visible
        onTriggered: if (!codexResetProcess.running) root.runCodexReset("status")
    }

    Component.onCompleted: Qt.callLater(function() { root.runCodexReset("status") })
    onVisibleChanged: if (visible && !codexResetProcess.running) root.runCodexReset("status")

    function claudeWeeklyBarChoices() {
        var summary = root.loadState("lastSummary", null)
        var providers = summary && Array.isArray(summary.providers) ? summary.providers : []
        var choices = []
        var seen = ({})
        for (var i = 0; i < providers.length; i++) {
            if (!providers[i] || providers[i].id !== "claude") continue
            var buckets = Array.isArray(providers[i].quotaBuckets) ? providers[i].quotaBuckets : []
            for (var j = 0; j < buckets.length; j++) {
                var bucket = buckets[j]
                if (bucket && bucket.id && bucket.allowance
                        && bucket.allowance.window === "weekly" && !seen[bucket.id]) {
                    choices.push(bucket)
                    seen[bucket.id] = true
                }
            }
            break
        }
        return choices
    }

    function loadClaudeWeeklySettings() {
        barShowClaudeWeeklyValue = root.loadValue("barShowClaudeWeekly", true) !== false
        var saved = root.loadValue("barClaudeWeeklyOverrides", {})
        barClaudeWeeklyOverrides = saved && typeof saved === "object" && !Array.isArray(saved) ? saved : {}
        cachedClaudeWeeklyChoices = claudeWeeklyBarChoices()
        claudeFiveHourReported = claudeReportsFiveHourWindow()
    }

    // The 5-hour switch only matters while Claude reports a five-hour window
    // for this account; the saved value is kept either way.
    function claudeReportsFiveHourWindow() {
        var summary = root.loadState("lastSummary", null)
        var providers = summary && Array.isArray(summary.providers) ? summary.providers : []
        for (var i = 0; i < providers.length; i++) {
            if (!providers[i] || providers[i].id !== "claude") continue
            var buckets = Array.isArray(providers[i].quotaBuckets) ? providers[i].quotaBuckets : []
            for (var j = 0; j < buckets.length; j++) {
                if (buckets[j] && buckets[j].allowance && buckets[j].allowance.window === "session") return true
            }
            return false
        }
        return false
    }

    function claudeBucketShownInBar(bucket) {
        if (!bucket || !bucket.id) return false
        var selected = barClaudeWeeklyOverrides[bucket.id]
        return typeof selected === "boolean" ? selected : barShowClaudeWeeklyValue
    }

    function setClaudeWeeklyBarBucket(bucket, selected) {
        if (!bucket || !bucket.id) return
        var overrides = Object.assign({}, barClaudeWeeklyOverrides)
        overrides[bucket.id] = selected
        barClaudeWeeklyOverrides = overrides
        root.saveValue("barClaudeWeeklyOverrides", overrides)
    }

    Connections {
        target: root.pluginService
        enabled: root.pluginService !== null

        function onPluginStateChanged(changedPluginId) {
            if (changedPluginId === root.pluginId) {
                root.cachedClaudeWeeklyChoices = root.claudeWeeklyBarChoices()
                root.claudeFiveHourReported = root.claudeReportsFiveHourWindow()
            }
        }
    }

    // A titled group of settings. PluginSettings reloads values only on its
    // direct children, so each group forwards loadValue to the controls it
    // contains (including nested groups). Groups deliberately never define
    // saveValue: the framework controls look for the first ancestor with both
    // saveValue and loadValue, and must keep resolving this page's root.
    // A collapsed or hidden group keeps its controls instantiated, so nothing
    // is reset or written when it is out of view. Expanded state is view-only.
    component SettingsGroup: Column {
        id: group

        property string title: ""
        property string summary: ""
        property bool nested: false
        property bool collapsible: false
        property bool expanded: true
        default property alias content: groupContent.data

        // Assigned as a property, not declared as a method, so the refresh
        // interval's loadValue() stays the first named one in this file.
        property var loadValue: function() { group.reloadContentValues() }

        function reloadContentValues() {
            var items = groupContent.children
            for (var i = 0; i < items.length; i++) {
                if (items[i] && items[i].loadValue) items[i].loadValue()
            }
        }

        width: parent.width
        spacing: Theme.spacingS

        Rectangle {
            width: parent.width
            height: 1
            visible: !group.nested
            color: Theme.outline
            opacity: 0.3
        }

        Item {
            id: groupHeader

            width: parent.width
            height: Math.max(group.collapsible ? 32 : 0, groupTitle.implicitHeight)
            visible: group.title !== ""
            activeFocusOnTab: group.collapsible
            Accessible.role: group.collapsible ? Accessible.Button : Accessible.StaticText
            Accessible.name: group.title + (group.collapsible ? (group.expanded ? "; expanded" : "; collapsed") : "")
            Accessible.onPressAction: if (group.collapsible) group.expanded = !group.expanded
            Keys.onSpacePressed: if (group.collapsible) group.expanded = !group.expanded
            Keys.onReturnPressed: if (group.collapsible) group.expanded = !group.expanded

            StyledRect {
                anchors.fill: parent
                radius: Theme.cornerRadius
                visible: group.collapsible
                color: groupHeaderMouse.containsMouse ? Theme.surfaceHover : "transparent"
                border.width: groupHeader.activeFocus ? 2 : 0
                border.color: Theme.primary
            }

            DIcon {
                id: groupChevron

                name: "expand_more"
                size: 18
                width: group.collapsible ? 18 : 0
                visible: group.collapsible
                color: Theme.surfaceVariantText
                rotation: group.expanded ? 180 : 0
                anchors.left: parent.left
                anchors.leftMargin: group.collapsible ? Theme.spacingXS : 0
                anchors.verticalCenter: parent.verticalCenter

                Behavior on rotation {
                    NumberAnimation { duration: Theme.shortDuration; easing.type: Theme.standardEasing }
                }
            }

            StyledText {
                id: groupTitle

                anchors.left: groupChevron.right
                anchors.leftMargin: group.collapsible ? Theme.spacingXS : 0
                anchors.right: parent.right
                anchors.verticalCenter: parent.verticalCenter
                text: group.title
                font.pixelSize: group.nested ? Theme.fontSizeMedium : Theme.fontSizeLarge
                font.weight: group.nested ? Font.Medium : Font.Bold
                color: Theme.surfaceText
                elide: Text.ElideRight
            }

            MouseArea {
                id: groupHeaderMouse

                anchors.fill: parent
                enabled: group.collapsible
                hoverEnabled: group.collapsible
                cursorShape: Qt.PointingHandCursor
                onClicked: group.expanded = !group.expanded
            }
        }

        StyledText {
            width: parent.width
            visible: group.summary !== ""
            text: group.summary
            wrapMode: Text.WordWrap
            font.pixelSize: Theme.fontSizeSmall
            color: Theme.surfaceVariantText
        }

        Column {
            id: groupContent

            width: parent.width
            spacing: Theme.spacingM
            visible: !group.collapsible || group.expanded
        }
    }

    SettingsGroup {
        title: "Display"
        summary: "Left / Used, Simple / Advanced, and the heatmap also switch from the dropdown."

        ToggleSetting {
            settingKey: "showCodex"
            label: "Show Codex"
            description: "Codex limits and local token history"
            defaultValue: true
        }

        ToggleSetting {
            settingKey: "showClaude"
            label: "Show Claude"
            description: "Claude limits and local token history"
            defaultValue: true
        }

        SelectionSetting {
            settingKey: "providerOrder"
            label: "Provider order"
            description: "Which provider comes first in the bar and dropdown"
            options: root.providerOrderOptions
            defaultValue: "codex"
        }

        ToggleSetting {
            settingKey: "showUsed"
            label: "Show used allowance"
            description: "Show what is used instead of what is left"
            defaultValue: false
        }

        ToggleSetting {
            settingKey: "includeCachedTokens"
            label: "Include cached tokens"
            description: "Count cached tokens in combined token totals"
            defaultValue: false
        }

        ToggleSetting {
            id: heatmapToggle

            settingKey: "barUsageColors"
            label: "Heatmap bar colors"
            description: "Quota bars shade from cool to hot instead of the status colors"
            defaultValue: false
        }

        SettingsGroup {
            title: "Heatmap options"
            nested: true
            visible: heatmapToggle.value

            SelectionSetting {
                settingKey: "heatmapPalette"
                label: "Colors"
                description: "Green to red, or the theme's accent, warning and error colors"
                options: root.heatmapPaletteOptions
                defaultValue: "fixed"
            }

            SelectionSetting {
                settingKey: "heatmapBasis"
                label: "Heat follows"
                description: "Usage: how much is used. Pace: how fast, for the time passed in the window."
                options: root.heatmapBasisOptions
                defaultValue: "usage"
            }
        }
    }

    SettingsGroup {
        title: "Top bar"
        summary: "Layout of the horizontal pill. The vertical pill always shows the most constrained quota."

        ToggleSetting {
            settingKey: "barShowProviderLogos"
            label: "Provider logos"
            description: "Logos beside each provider's quotas; names when off"
            defaultValue: true
        }

        ToggleSetting {
            settingKey: "brandLogoColors"
            label: "Brand-colored logos"
            description: "Brand colors instead of the theme accent"
            defaultValue: false
        }

        ToggleSetting {
            settingKey: "barShowPluginIcon"
            label: "Plugin icon"
            description: "Generic monitoring icon at the start of the pill"
            defaultValue: false
        }

        ToggleSetting {
            id: barQuotaBarsToggle

            settingKey: "barQuotaBars"
            label: "Quota bars instead of text"
            description: "Small stacked bars per provider instead of percentages"
            defaultValue: false
        }

        ToggleSetting {
            settingKey: "compactPill"
            label: "Compact pill"
            description: "One quota per provider: the most constrained"
            defaultValue: false
            visible: !barQuotaBarsToggle.value
        }

        SettingsGroup {
            title: "Quota bar options"
            nested: true
            visible: barQuotaBarsToggle.value

            SliderSetting {
                settingKey: "barQuotaBarWidth"
                label: "Bar width · " + value + " px"
                description: "Width of each quota bar"
                minimum: 16
                maximum: 120
                defaultValue: 40
                unit: "px"
            }

            SelectionSetting {
                settingKey: "barLabelLeft"
                label: "Left label"
                description: "Quota tag (5h, w, model initial), reset time or percent; credit bars show their amount in place of a reset time"
                options: root.barLabelOptions
                defaultValue: "none"
            }

            SelectionSetting {
                settingKey: "barLabelRight"
                label: "Right label"
                description: "The same choices for the other side"
                options: root.barLabelOptions
                defaultValue: "none"
            }

            ToggleSetting {
                settingKey: "barPaceMarker"
                label: "Pace marker"
                description: "Tick where the fill would be at an even pace"
                defaultValue: false
            }
        }
    }

    SettingsGroup {
        title: "Quotas in the top bar"
        summary: "Which limits each provider contributes to the pill. The dropdown always lists every quota."

        ToggleSetting {
            settingKey: "barShowClaudeSession"
            label: "Claude 5-hour session"
            description: "Claude's current five-hour window"
            defaultValue: true
            visible: root.claudeFiveHourReported
        }

        ToggleSetting {
            settingKey: "barShowClaudeWeekly"
            label: "New Claude weekly limits"
            description: "Applies to each limit you have not switched individually below"
            defaultValue: true
        }

        Column {
            id: weeklyQuotaSettings

            width: parent.width
            spacing: Theme.spacingS

            property var loadValue: function() {
                root.loadClaudeWeeklySettings()
            }

            Component.onCompleted: Qt.callLater(weeklyQuotaSettings.loadValue)

            StyledText {
                width: parent.width
                visible: root.cachedClaudeWeeklyChoices.length === 0
                text: "No Claude weekly limits reported yet; they follow the switch above."
                wrapMode: Text.WordWrap
                font.pixelSize: Theme.fontSizeSmall
                color: Theme.surfaceVariantText
            }

            Repeater {
                model: root.cachedClaudeWeeklyChoices

                delegate: Row {
                    required property var modelData

                    // Indented under the default switch they refine.
                    x: Theme.spacingL
                    width: parent ? parent.width - Theme.spacingL : 0
                    spacing: Theme.spacingM

                    StyledText {
                        width: parent.width - weeklyBucketToggle.width - Theme.spacingM
                        anchors.verticalCenter: parent.verticalCenter
                        text: "Claude · " + (modelData.id === "general-weekly"
                                ? "Weekly (all models)" : (modelData.label || modelData.id))
                        textFormat: Text.PlainText
                        wrapMode: Text.WordWrap
                        font.pixelSize: Theme.fontSizeMedium
                        font.weight: Font.Medium
                        color: Theme.surfaceText
                    }

                    DToggle {
                        id: weeklyBucketToggle

                        anchors.verticalCenter: parent.verticalCenter
                        checked: root.claudeBucketShownInBar(modelData)
                        onToggled: isChecked => root.setClaudeWeeklyBarBucket(modelData, isChecked)
                    }
                }
            }
        }

        ToggleSetting {
            settingKey: "barShowClaudeCredits"
            label: "Claude extra-use credits"
            description: "Balance in the pill, or a bar in quota-bar mode"
            defaultValue: false
        }

        ToggleSetting {
            settingKey: "barShowCodexCredits"
            label: "Codex credits"
            description: "Balance in the pill, or a bar in quota-bar mode"
            defaultValue: false
        }
    }

    SettingsGroup {
        title: "Collection"
        summary: "How often providers are contacted. Countdowns and redraws never contact a provider."

        Column {
            id: refreshIntervalSetting

            property string settingKey: "refreshInterval"
            property int refreshSeconds: 300

            width: parent.width
            spacing: Theme.spacingS

            function normalizedSeconds(value) {
                var seconds = Number(value)
                if (!isFinite(seconds) || seconds <= 0) seconds = 300
                return Math.max(180, Math.min(3600, Math.round(seconds / 60) * 60))
            }

            function loadValue() {
                var saved = root.loadValue("refreshInterval", 300)
                var normalized = normalizedSeconds(saved)
                refreshSeconds = normalized
                if (root.pluginService && normalized !== Number(saved))
                    root.saveValue("refreshInterval", normalized)
            }

            function setMinutes(minutes) {
                var seconds = normalizedSeconds(Math.round(minutes) * 60)
                refreshSeconds = seconds
                root.saveValue("refreshInterval", seconds)
            }

            Component.onCompleted: loadValue()

            StyledText {
                text: "Usage refresh interval"
                font.pixelSize: Theme.fontSizeMedium
                font.weight: Font.Medium
                color: Theme.surfaceText
            }

            StyledText {
                text: "Quota polls and local history scans. An armed Codex reset is checked at the same pace, so long intervals can miss a brief expiry window."
                width: parent.width
                wrapMode: Text.WordWrap
                font.pixelSize: Theme.fontSizeSmall
                color: Theme.surfaceVariantText
            }

            Row {
                width: parent.width
                spacing: Theme.spacingM

                StyledText {
                    id: refreshIntervalValue

                    text: Math.round(refreshIntervalSetting.refreshSeconds / 60) + " min"
                    anchors.verticalCenter: parent.verticalCenter
                    font.pixelSize: Theme.fontSizeMedium
                    font.weight: Font.Medium
                    color: Theme.primary
                }

                Item { width: Math.max(0, parent.width - refreshIntervalValue.width - resetRefreshInterval.width - parent.spacing * 2); height: 1 }

                DButton {
                    id: resetRefreshInterval

                    text: "Reset to 5 min"
                    buttonHeight: 32
                    enabled: refreshIntervalSetting.refreshSeconds !== 300
                    activeFocusOnTab: true
                    Accessible.role: Accessible.Button
                    Accessible.name: text
                    Accessible.onPressAction: if (enabled) refreshIntervalSetting.setMinutes(5)
                    Keys.onEnterPressed: if (enabled) refreshIntervalSetting.setMinutes(5)
                    Keys.onReturnPressed: if (enabled) refreshIntervalSetting.setMinutes(5)
                    Keys.onSpacePressed: if (enabled) refreshIntervalSetting.setMinutes(5)
                    onClicked: refreshIntervalSetting.setMinutes(5)
                }
            }

            Item {
                id: refreshSliderArea

                width: parent.width
                height: 68

                DSlider {
                    id: refreshSlider

                    anchors.top: parent.top
                    width: parent.width
                    value: Math.round(refreshIntervalSetting.refreshSeconds / 60)
                    minimum: 3
                    maximum: 60
                    step: 1
                    unit: " min"
                    wheelEnabled: false
                    thumbOutlineColor: Theme.withAlpha(Theme.surfaceContainerHighest, Theme.popupTransparency)
                    onSliderValueChanged: newValue => refreshIntervalSetting.setMinutes(newValue)
                }

                Rectangle {
                    id: defaultMarker

                    readonly property real markerRatio: (5 - refreshSlider.minimum) / (refreshSlider.maximum - refreshSlider.minimum)

                    // DSlider's four-pixel handle travels across width - 4.
                    x: Math.round(markerRatio * (parent.width - 4) + 1)
                    y: 15
                    width: 2
                    height: 18
                    radius: 1
                    color: Theme.primary
                    z: 2

                    MouseArea {
                        anchors.centerIn: parent
                        width: 20
                        height: 32
                        cursorShape: Qt.PointingHandCursor
                        onClicked: refreshIntervalSetting.setMinutes(5)
                    }
                }

                StyledText {
                    text: "Default 5 min"
                    x: Math.max(0, Math.min(parent.width - width, defaultMarker.x + defaultMarker.width / 2 - width / 2))
                    anchors.bottom: parent.bottom
                    font.pixelSize: Theme.fontSizeSmall
                    font.weight: Font.Medium
                    color: Theme.primary
                }

                StyledText {
                    text: "60 min"
                    anchors.right: parent.right
                    anchors.bottom: parent.bottom
                    font.pixelSize: Theme.fontSizeSmall
                    color: Theme.surfaceVariantText
                }
            }
        }

        ToggleSetting {
            settingKey: "refreshOnOpen"
            label: "Refresh when the dropdown opens"
            description: "Like the Refresh button: quotas are fetched only once the interval has passed"
            defaultValue: false
        }
    }

    SettingsGroup {
        title: "Codex earned reset"

        Column {
            id: codexResetSetting

            width: parent.width
            spacing: Theme.spacingS

            DToggle {
                id: codexAutoResetToggle

                width: parent.width
                text: codexResetProcess.running ? "Checking reset..."
                        : !root.codexResetReady ? "Cancel auto reset" : "Auto-use one reset"
                checked: root.codexResetStatus.armed === true
                toggling: codexResetProcess.running
                enabled: !codexResetProcess.running
                activeFocusOnTab: true
                Accessible.role: Accessible.CheckBox
                Accessible.name: text
                Accessible.checked: checked
                Accessible.description: "Uses one eligible earned reset, then turns itself off."
                Accessible.onPressAction: handleClick()
                Accessible.onToggleAction: handleClick()
                Keys.onSpacePressed: handleClick()
                Keys.onReturnPressed: handleClick()
                onClicked: root.runCodexReset(!root.codexResetReady
                        || root.codexResetStatus.armed ? "disarm" : "arm")

                Rectangle {
                    anchors.fill: parent
                    color: "transparent"
                    radius: Theme.cornerRadius
                    border.width: codexAutoResetToggle.activeFocus ? 2 : 0
                    border.color: Theme.primary
                }
            }

            StyledText {
                width: parent.width
                text: "Uses one eligible reset at 99% usage or just before it expires, then turns itself off."
                textFormat: Text.PlainText
                wrapMode: Text.WordWrap
                font.pixelSize: Theme.fontSizeSmall
                color: Theme.surfaceVariantText
            }

            StyledText {
                width: parent.width
                text: root.codexResetDetailText()
                textFormat: Text.PlainText
                wrapMode: Text.WordWrap
                font.pixelSize: Theme.fontSizeSmall
                font.weight: Font.Medium
                color: root.codexResetStatus.error ? Theme.error
                        : root.codexResetStatus.armed === true ? Theme.warning : Theme.surfaceVariantText
            }

            DankToggle {
                id: codexExpiryGuardToggle

                width: parent.width
                text: codexResetProcess.running ? "Checking reset..."
                        : !root.codexResetReady ? "Cancel expiry use" : "Use resets before they expire"
                checked: root.codexResetStatus.expiryGuard === true
                toggling: codexResetProcess.running
                enabled: !codexResetProcess.running
                activeFocusOnTab: true
                Accessible.role: Accessible.CheckBox
                Accessible.name: text
                Accessible.checked: checked
                Accessible.description: "Uses each earned reset shortly before it expires, and stays on."
                Accessible.onPressAction: handleClick()
                Accessible.onToggleAction: handleClick()
                Keys.onSpacePressed: handleClick()
                Keys.onReturnPressed: handleClick()
                onClicked: root.runCodexReset(!root.codexResetReady
                        || root.codexResetStatus.expiryGuard ? "expiry-off" : "expiry-on")

                Rectangle {
                    anchors.fill: parent
                    color: "transparent"
                    radius: Theme.cornerRadius
                    border.width: codexExpiryGuardToggle.activeFocus ? 2 : 0
                    border.color: Theme.primary
                }
            }

            StyledText {
                width: parent.width
                text: "Uses each reset shortly before it expires, only when Codex has usage to reset. Never fires at 99%; stays on until you turn it off."
                textFormat: Text.PlainText
                wrapMode: Text.WordWrap
                font.pixelSize: Theme.fontSizeSmall
                color: Theme.surfaceVariantText
            }

            StyledText {
                width: parent.width
                text: root.codexExpiryGuardDetailText()
                visible: root.codexResetStatus.stateKnown !== false
                textFormat: Text.PlainText
                wrapMode: Text.WordWrap
                font.pixelSize: Theme.fontSizeSmall
                font.weight: Font.Medium
                color: root.codexResetStatus.expiryGuardState === "error" || root.codexResetStatus.expiryGuardError ? Theme.error
                        : root.codexResetStatus.expiryGuardState === "attempted" ? Theme.warning : Theme.surfaceVariantText
            }
        }
    }

    SettingsGroup {
        title: "Automation and notifications"
        collapsible: true
        expanded: false

        ToggleSetting {
            id: claudePrimeToggle
            settingKey: "claudePrimeEnabled"
            label: "Claude prime"
            description: "Starts Claude's five-hour window with a tiny request when it is idle. Only on plans with a five-hour window; uses a little usage."
            defaultValue: false
        }

        SettingsGroup {
            title: "Claude prime limits"
            nested: true
            visible: claudePrimeToggle.value

            SliderSetting {
                settingKey: "claudePrimeActiveFrom"
                label: "Active from · " + (value < 10 ? "0" : "") + value + ":00"
                description: "Local hour from which prime may start a window"
                minimum: 0
                maximum: 23
                defaultValue: 7
                unit: ":00"
            }

            SliderSetting {
                settingKey: "claudePrimeActiveUntil"
                label: "Active until · " + (value < 10 ? "0" : "") + value + ":00"
                description: "The same hour as Active from means all day"
                minimum: 0
                maximum: 24
                defaultValue: 23
                unit: ":00"
            }

            SliderSetting {
                settingKey: "claudePrimeMinWeeklyLeft"
                label: "Keep weekly headroom · " + (value > 0 ? value + "%" : "off")
                description: "Skip priming when less of the weekly limit is left"
                minimum: 0
                maximum: 50
                defaultValue: 10
                unit: "%"
            }

            SliderSetting {
                settingKey: "claudePrimeDailyCap"
                label: "Most primes per day · " + value
                minimum: 1
                maximum: 10
                defaultValue: 5
            }
        }

        ToggleSetting {
            settingKey: "publicResetAnnouncements"
            label: "Public reset announcements (Alpha)"
            description: "Third-party reports via TokenResets, not guarantees for your account. The feed host sees your IP address; no account data is sent."
            defaultValue: false
        }

        ToggleSetting {
            settingKey: "systemNotifications"
            label: "Desktop notifications"
            description: "Notify on new reset history changes and announcements"
            defaultValue: true
        }
    }
}
