package app.pinky.companion

import android.view.Display
import app.pinky.companion.OverlayDisplays.Seen
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class OverlayDisplaysTest {

    @Test
    fun valueHostsItsOwnTasks() {
        // As measured on a Pixel 10a with Android 17: without
        // own_content_only the display mirrors the main one.
        assertEquals("720x1616/320,own_content_only", OverlayDisplays.value(720, 1616, 320))
        assertEquals("1080x2424/420,own_content_only", OverlayDisplays.value(1080, 2424, 420))
    }

    @Test
    fun valueKeepsToAndroidsRange() {
        assertNull(OverlayDisplays.value(99, 1600, 320))
        assertNull(OverlayDisplays.value(720, 4097, 320))
        assertNull(OverlayDisplays.value(0, 0, 0))
        // A density out of range is brought into it rather than refused.
        assertEquals("720x1600/120,own_content_only", OverlayDisplays.value(720, 1600, 80))
        assertEquals("720x1600/640,own_content_only", OverlayDisplays.value(720, 1600, 900))
    }

    private val overlayFlags = Display.FLAG_PRESENTATION or OverlayDisplays.FLAG_TRUSTED

    @Test
    fun addedIsTheNewPublicPresentationDisplay() {
        val before = setOf(0, 2)
        assertEquals(
            5,
            OverlayDisplays.added(before, listOf(Seen(0, 0), Seen(2, Display.FLAG_PRESENTATION), Seen(5, overlayFlags))),
        )
    }

    @Test
    fun addedWaitsAndRefusesWhatIsNotOurs() {
        val before = setOf(0)
        // Not there yet.
        assertNull(OverlayDisplays.added(before, listOf(Seen(0, 0))))
        // A private virtual display another app made meanwhile.
        assertNull(OverlayDisplays.added(before, listOf(Seen(0, 0), Seen(7, Display.FLAG_PRIVATE or Display.FLAG_PRESENTATION))))
        // Not a presentation display.
        assertNull(OverlayDisplays.added(before, listOf(Seen(0, 0), Seen(7, OverlayDisplays.FLAG_TRUSTED))))
        // Two candidates: no telling which is ours.
        assertNull(OverlayDisplays.added(before, listOf(Seen(0, 0), Seen(7, overlayFlags), Seen(8, overlayFlags))))
    }
}
