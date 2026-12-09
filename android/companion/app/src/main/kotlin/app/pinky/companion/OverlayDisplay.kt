package app.pinky.companion

import android.Manifest
import android.annotation.SuppressLint
import android.content.Context
import android.content.SharedPreferences
import android.content.pm.PackageManager
import android.hardware.display.DisplayManager
import android.os.Build
import android.os.SystemClock
import android.provider.Settings
import android.util.Log
import android.view.Display
import org.json.JSONObject

/**
 * A background screen without Wireless debugging
 * (docs/notes/android-overlay-display.md). Android's developer option
 * "Simulate secondary displays" is the global setting
 * overlay_display_devices; with the flag own_content_only, the display
 * Android adds for it is trusted and public and hosts tasks of its own, so
 * an ordinary app may start activities there (ActivityOptions
 * .setLaunchDisplayId) and its accessibility service reads, captures and
 * touches it like the main display. Android shows the display itself, in a
 * floating window the person can move.
 *
 * Writing the setting needs WRITE_SECURE_SETTINGS, which only the person
 * can grant, once, from a computer:
 *
 *     adb shell pm grant app.pinky.companion android.permission.WRITE_SECURE_SETTINGS
 *
 * The setting belongs to the person too: Pinky writes it only while it is
 * empty, remembers what it wrote, and empties it again only while it still
 * holds that value, also after a crash (cleanUp).
 */
class OverlayDisplay(private val context: Context) {

    private val prefs: SharedPreferences by lazy { context.getSharedPreferences(PREFS, Context.MODE_PRIVATE) }

    /** Whether this phone and this app can have the display: Android 16 and the permission. */
    fun available(): Boolean =
        Build.VERSION.SDK_INT >= OverlayDisplays.MIN_SDK &&
            context.checkSelfPermission(Manifest.permission.WRITE_SECURE_SETTINGS) == PackageManager.PERMISSION_GRANTED

    /** The display Pinky opened, while it is there; null otherwise. Any thread. */
    fun current(): Int? {
        val ours = prefs.getString(KEY_VALUE, null) ?: return null
        if (setting() != ours) return null
        val id = prefs.getInt(KEY_ID, Display.INVALID_DISPLAY)
        return if (id != Display.INVALID_DISPLAY && displayManager().getDisplay(id) != null) id else null
    }

    /**
     * overlay_display: `op` is `open` (with `width`, `height` and
     * `density_dpi`), `close` or `state`. Open returns the display Pinky
     * already has, or adds one and waits for Android to create it.
     * Blocks for up to OPEN_WAIT_MS: not on the accessibility worker.
     */
    fun handle(req: JSONObject): String = when (val op = req.optString("op")) {
        "open" -> reply(open(req.getInt("width"), req.getInt("height"), req.getInt("density_dpi")))
        "close" -> {
            close()
            reply(null)
        }
        "state" -> reply(current())
        else -> throw RequestError("bad_request", "unknown overlay_display op: $op")
    }

    @SuppressLint("ApplySharedPref")
    @Synchronized
    private fun open(w: Int, h: Int, dpi: Int): Int {
        if (Build.VERSION.SDK_INT < OverlayDisplays.MIN_SDK) {
            throw RequestError("unsupported", "the overlay display needs Android 16")
        }
        if (!available()) {
            throw RequestError(
                "unsupported",
                "Pinky may not change overlay_display_devices: grant it once with " +
                    "adb shell pm grant ${context.packageName} android.permission.WRITE_SECURE_SETTINGS",
            )
        }
        val value = OverlayDisplays.value(w, h, dpi)
            ?: throw RequestError("bad_request", "an overlay display of ${w}x$h at $dpi dpi is out of Android's range")
        current()?.let { return it }
        val now = setting()
        if (!now.isNullOrEmpty() && now != prefs.getString(KEY_VALUE, null)) {
            throw RequestError("busy", "Simulate secondary displays is in use (overlay_display_devices is \"$now\")")
        }
        val dm = displayManager()
        val before = dm.displays.map { it.displayId }.toSet()
        // Kept before the write, so that a crash right after it is cleaned up.
        prefs.edit().putString(KEY_VALUE, value).remove(KEY_ID).commit()
        if (!Settings.Global.putString(context.contentResolver, OverlayDisplays.SETTING, value)) {
            prefs.edit().clear().commit()
            throw RequestError("action_failed", "Android refused to change overlay_display_devices")
        }
        val deadline = SystemClock.uptimeMillis() + OPEN_WAIT_MS
        while (true) {
            val id = OverlayDisplays.added(before, dm.displays.map { OverlayDisplays.Seen(it.displayId, it.flags) })
            if (id != null) {
                prefs.edit().putInt(KEY_ID, id).commit()
                Log.i(TAG, "opened display $id ($value)")
                return id
            }
            if (SystemClock.uptimeMillis() >= deadline) {
                close()
                throw RequestError("action_failed", "Android did not add the overlay display within ${OPEN_WAIT_MS / 1000} s")
            }
            Thread.sleep(POLL_MS)
        }
    }

    /**
     * Removes the display Pinky opened: Android moves its tasks to the
     * bottom of the main display's, under what the person sees. Leaves the
     * setting alone when the person changed it since.
     */
    @SuppressLint("ApplySharedPref")
    @Synchronized
    fun close() {
        val ours = prefs.getString(KEY_VALUE, null) ?: return
        if (setting() == ours) {
            try {
                Settings.Global.putString(context.contentResolver, OverlayDisplays.SETTING, null)
                Log.i(TAG, "closed the overlay display")
            } catch (e: SecurityException) {
                Log.w(TAG, "cannot close the overlay display", e)
                return // the permission went: keep what Pinky wrote, to try again later
            }
        }
        prefs.edit().clear().commit()
    }

    /** Closes a display that a crash or a restart left open. */
    fun cleanUp() {
        if (prefs.contains(KEY_VALUE)) close()
    }

    private fun setting(): String? = Settings.Global.getString(context.contentResolver, OverlayDisplays.SETTING)

    private fun displayManager(): DisplayManager = context.getSystemService(DisplayManager::class.java)

    private fun reply(id: Int?): String {
        val j = Json()
        j.beginObject()
        j.field("available", available())
        if (id != null) {
            val d = displayManager().getDisplay(id)
            j.field("display", id)
            if (d != null) {
                j.field("trusted", d.flags and OverlayDisplays.FLAG_TRUSTED != 0)
                j.field("private", d.flags and Display.FLAG_PRIVATE != 0)
            }
        }
        j.endObject()
        return j.toString()
    }

    private companion object {
        const val TAG = "PinkyOverlayDisplay"
        const val PREFS = "overlay_display"
        const val KEY_VALUE = "value"
        const val KEY_ID = "id"
        const val OPEN_WAIT_MS = 5_000L
        const val POLL_MS = 50L
    }
}

/** The parts of OverlayDisplay free of Android, for unit tests. */
object OverlayDisplays {

    /** Android's developer option "Simulate secondary displays". */
    const val SETTING = "overlay_display_devices"

    /**
     * The first Android whose accessibility tracks an overlay display:
     * through Android 15, AccessibilityManagerService.isValidDisplay()
     * rejects every Display.TYPE_OVERLAY display, so
     * getWindowsOnAllDisplays() never lists it and Pinky could not read it.
     * Android 16 (API 36) is the first without that check.
     */
    const val MIN_SDK = 36

    /** Display.FLAG_TRUSTED, hidden from apps. */
    const val FLAG_TRUSTED = 1 shl 7

    // OverlayDisplayAdapter's limits: a size from 100 to 4096 pixels a
    // side, a density from DENSITY_LOW to DENSITY_XXXHIGH.
    private const val MIN_SIDE = 100
    private const val MAX_SIDE = 4096
    private const val MIN_DPI = 120
    private const val MAX_DPI = 640

    /**
     * The setting's value for one display of w×h pixels at dpi that hosts
     * its own tasks (own_content_only; without it the display mirrors the
     * main one and cannot host tasks), or null when Android would ignore
     * it.
     */
    fun value(w: Int, h: Int, dpi: Int): String? {
        if (w !in MIN_SIDE..MAX_SIDE || h !in MIN_SIDE..MAX_SIDE) return null
        return "${w}x$h/${dpi.coerceIn(MIN_DPI, MAX_DPI)},own_content_only"
    }

    /** A display DisplayManager lists: its id and flags. */
    data class Seen(val id: Int, val flags: Int)

    /**
     * The display Android added for the setting: the one display listed
     * now and not before that is a public presentation display. Its name
     * is no help: Android translates it ("Overlay #1", "Superposition n° 1").
     * Null while there is none, or more than one.
     */
    fun added(before: Set<Int>, now: List<Seen>): Int? {
        val fresh = now.filter {
            it.id !in before && it.id != Display.DEFAULT_DISPLAY &&
                it.flags and Display.FLAG_PRESENTATION != 0 && it.flags and Display.FLAG_PRIVATE == 0
        }
        return fresh.singleOrNull()?.id
    }
}
