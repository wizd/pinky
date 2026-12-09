# On-phone tasks on a background screen, without Wireless debugging

The background screen ([android-wadb.md](android-wadb.md)) needs the shell user's rights, which Pinky gets by pairing with the phone's own Wireless debugging: a pairing to set up, Wi-Fi, and Wireless debugging to turn on again after each restart. There is a second way to a display that an ordinary app can start apps on, read and touch, if the person grants Pinky one permission once from a computer. This note has the measurements and the parts built so far; the task flow does not use it yet ([left](#left)).

## The route

Android's developer option **Simulate secondary displays** is the global setting `overlay_display_devices`. Its value lists displays, `<width>x<height>/<dpi>`, each with optional flags. With the flag `own_content_only` the display Android adds is:

- of type `OVERLAY`, with `FLAG_TRUSTED` and `FLAG_PRESENTATION` and without `FLAG_PRIVATE`, and `canHostTasks true` in `dumpsys display`. Without the flag it mirrors the main display and `canHostTasks` is false.
- trusted and public, so an ordinary app may start activities there with `ActivityOptions.makeBasic().setLaunchDisplayId(id)`: step 2 of the rule in [android-virtual-display.md](android-virtual-display.md#what-android-allows-an-ordinary-app) applies only to untrusted displays.
- open to accessibility services like the main display from Android 16: `getWindowsOnAllDisplays()` lists it (with `flagRetrieveInteractiveWindows`), `takeScreenshot(displayId)` captures it and `GestureDescription.Builder.setDisplayId(id)` touches it. Before, it is not ([below](#android-16-and-later)).
- shown by Android itself, in a floating window the person can move (half the size, 80 % opaque on the emulator). Touches on that window do not reach the display's content.

Writing a global setting needs `WRITE_SECURE_SETTINGS`, which Android never grants an app by itself. The person grants it once, from a computer, and nothing stays connected afterwards:

```sh
adb shell pm grant app.pinky.companion android.permission.WRITE_SECURE_SETTINGS
```

(`app.pinky.companion.dev` for a debug build.) It survives restarts and updates; uninstalling Pinky or `pm revoke` takes it away. The manifest declares it so that the grant is possible.

If Pinky's process is killed while a display is open (a force stop, for example), Android keeps its floating window up until Pinky's service starts again, which then empties the setting. The person can also close it themselves in Developer options › Simulate secondary displays › None. On Android 16 a force stop also turns the accessibility service off, so the window stays until the person turns Pinky on again (emulator, below).

When the setting is emptied again, the display goes away and Android moves its tasks to the bottom of the main display's stack, under what the person sees, not on top of it.

The display's name is translated ("Overlay #1", "Superposition n° 1" on a phone in French), so Pinky never finds it by name.

### The back trap

`performGlobalAction(GLOBAL_ACTION_BACK)` goes to the main display, the person's, even while accessibility reports the focus on the overlay display (measured on a Pixel 10a, Android 17). Pinky must never press back that way for this display: it would act on whatever the person is doing. Back there is a tap outside an open menu (only the menu is listed among accessibility's windows then), or the app's own back or up button. The companion refuses `global` `back` on the overlay display with `unsupported`, before its focus check.

### Android 16 and later

Through Android 15, `AccessibilityManagerService.isValidDisplay()` returns false for every `Display.TYPE_OVERLAY` display (android13-release, android14-release and android15-release); android16-release is the first without that check. On Android 13 to 15 accessibility never tracks the overlay display, so `getWindowsOnAllDisplays()` does not list it and `tree` there ends in `unsupported`, while `open` would still put Android's floating window on the person's screen. So the companion offers `overlay_display` from Android 16 (API 36) only (`OverlayDisplays.MIN_SDK`), not from Android 13 as the background screen over Wireless debugging does.

## Measurements

| Where | What | Result |
| --- | --- | --- |
| Pixel 10a, Android 17, prototyped in another project | `overlay_display_devices` = `720x1616/320,own_content_only` | An `OVERLAY` display, trusted, presentation; without `own_content_only` it mirrors the main display and `canHostTasks` is false |
| Same | Clock started on it with `setLaunchDisplayId` from an ordinary app; observe, tap, swipe, capture through the accessibility service | All worked, while another app stayed on the main display |
| Same | Global back with the focus reported on the overlay display | Went to the main display |
| Same | Setting emptied | Display gone, its task at the bottom of the main display's stack |
| Emulator `sdk_gphone64_arm64`, Android 17 (API 37), 2026-12-07, `overlaycheck` below | Open at the main display's size (1080×2424, 420 dpi) | Display 3 in 122–245 ms, trusted, not private; `dumpsys display`: `type OVERLAY`, `FLAG_PRESENTATION, FLAG_OWN_CONTENT_ONLY, FLAG_TRUSTED`, `canHostTasks true`; Android's window 540×1212, alpha 0.8 |
| Same | Settings started on it (`launch` with `display`) | 39–99 ms; `dumpsys activity`: Settings' task on display 3, the home screen still on display 0 |
| Same | `tree` of display 3 | 44 nodes of Settings within 0.5 s (the first read can be the one-node splash screen); the main display still showed the home screen |
| Same | `screenshot` of display 3 | 1080×2424 JPEG in 170 ms |
| Same | A swipe on display 3 | Done in 310 ms |
| Same | `global` `back` on display 3 | Refused, `unsupported` |
| Same | Close | Setting back to empty, display gone; Settings' task at the bottom of display 0, not visible |
| Emulator `sdk_gphone64_arm64`, Android 16 (API 36, `google_apis`), 2026-12-08, `overlaycheck` | The whole check, twice | `ping` lists `overlay_display`; open at 1080×2400, 420 dpi: display 2 (then 3) in 161 / 122 ms, trusted, not private; `launch` Settings there 23 / 20 ms; `tree` 37 / 43 nodes of Settings in 923 / 451 ms while the main display still showed the launcher; `screenshot` 1080×2400 JPEG in 226 / 132 ms; swipe 327 / 338 ms; `global` `back` refused, `unsupported`; close 32 ms, setting `null` again (the second run's close was cut short by the force stop below) |
| Same | `dumpsys display` and `dumpsys activity` with the display open | `type OVERLAY`, `FLAG_PRESENTATION, FLAG_OWN_CONTENT_ONLY, FLAG_TRUSTED`; Settings' task resumed on display 3, the launcher on display 0. Unlike Android 17, the display's `DisplayInfo` reads `canHostTasks false`, yet the launch landed there and accessibility read it |
| Same | `am force-stop` with the display open | Setting and display stayed, and Android turned the accessibility service off; once the service was turned on again it emptied the setting and the display went away |

Not measured: Android 16 and 17 on real phones other than the Pixel 10a, other makers' phones (vendors may change the developer option or its window), the phone locked or its screen off with the display open, the keyboard on the display, apps that refuse secondary displays, battery cost.

## What is built

| Part | Where | What it does |
| --- | --- | --- |
| Overlay display | `OverlayDisplay.kt` | `available()`: Android 16 or later ([why](#android-16-and-later)) and the permission. `open(w, h, dpi)` writes `<w>x<h>/<dpi>,own_content_only` only while the setting is empty or holds Pinky's own value (else `busy`: the person uses the developer option), then waits up to 5 s for a new public presentation display (`OverlayDisplays.added`). `close()` empties the setting only while it still holds what Pinky wrote. What Pinky wrote is kept in its preferences before the write, and the service empties it when it starts again, so a crash or a reboot does not leave the window behind. The service closes it when it stops |
| Protocol | `RequestHandler`, `Actions` | `overlay_display` (`open`, `close`, `state`), for the app's own uid only, in builds that run tasks on the phone; `launch` takes `display`; `global` `back` on the overlay display answers `unsupported`; `ping` lists `overlay_display` while it is available |
| Go client | `internal/driver/android/companion/overlay.go` | `FeatureOverlayDisplay`, `OpenOverlayDisplay`, `OverlayDisplayState`, `CloseOverlayDisplay`, `Launch` with a display |
| Check | `internal/driver/android/companion/cmd/overlaycheck` | Runs the whole path on a phone or an emulator as the app's uid (`run-as` with a debug build): open, start an app, read, capture, swipe, back refused, close |
| Tests | `OverlayDisplaysTest.kt`, `overlay_test.go` | The setting's value and Android's limits, finding the new display among others, the client's requests and errors |

`tree`, `set_text`, `gesture`, `screenshot` and `events` take the display's id as they take any display's, and work there unchanged.

## Left

The local driver (`internal/driver/android/local/background.go`) runs background displays through the scrcpy server only: it starts apps with it, injects keys and the person's touches with it, and plays its video in Pinky's floating window (`AgentWindow`). Putting tasks on the overlay display takes, roughly:

- **A second kind of `Background`** for the overlay display: open and close it through the companion, start apps with `launch` and a display, read and act with the display's id as today. Back as a tap outside a menu or on the app's up button, never the global action; home and recents have no meaning there. `launchGrace` applies as is (the first read may be the splash screen).
- **The choice of route** in `OpenBackground`: Wireless debugging when it is set up and connected (a hidden display the person can take over from Pinky's window), the overlay display when the companion offers `overlay_display`, else the main screen. The grant alone turns the route on: the `adb` grant is already a deliberate act, so there is no second switch. Settings › Background screen should show that this route is in use and let the person turn it off without a computer; the setup screen could explain the `adb` line.
- **The floating window**: Android draws its own, so Pinky's `AgentWindow` has no video to show (`Stream` unsupported) and must not open for this route, nor wait on `no_display`. Taking over is not possible through Android's window (touches do not reach the content); the person can stop the task from the pill, or the takeover could move the task to the main display.
- **Real phones**: the whole path on Android 16 and 17 phones of other makers, locked and with the screen off.

## Security

`WRITE_SECURE_SETTINGS` lets an app change any global and secure setting, not only this one. Every build declares it, release builds included, since they run tasks on the phone too; the declaration does nothing until the person grants it from a computer. Pinky writes only `overlay_display_devices`, only when its own core asks over its own uid's connection, and never overwrites a value the person set. The grant needs a computer with USB debugging, as a deliberate act of the person; Pinky never asks for it by itself and does not use it to turn Wireless debugging on ([android-wadb.md](android-wadb.md#security)).
