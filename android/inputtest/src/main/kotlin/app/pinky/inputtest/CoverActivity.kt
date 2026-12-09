package app.pinky.inputtest

import android.app.Activity
import android.graphics.Color
import android.os.Bundle
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.Button
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView

/**
 * A list that runs on under views of its own window, as an app's bottom
 * bar with a Post button and a floating button lie over its content
 * (GitHub issue #267). Android's accessibility gives a row half under the
 * bar its whole bounds and calls it visible to the user, so this screen
 * shows what Pinky makes of such rows. The line at the top (`last`) names
 * what the last tap reached: a row, Draft, Post, Add, or the bar.
 *
 * Extras:
 * - scroll (int, pixels): scroll the list this far once it is laid out.
 * - gap (boolean): leave an empty middle third in the bar, so that a row's
 *   middle lies under the bar between its buttons rather than under Post.
 * - bar_clickable (boolean): the bar itself takes touches, as many apps'
 *   bars do; without it a touch between its buttons goes through to the
 *   row below.
 */
class CoverActivity : Activity() {

    private lateinit var last: TextView

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_cover)
        last = findViewById(R.id.last)
        val rows = findViewById<LinearLayout>(R.id.rows)
        val height = TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP, 64f, resources.displayMetrics).toInt()
        for (i in 1..40) {
            val row = TextView(this).apply {
                text = "Row $i"
                gravity = Gravity.CENTER_VERTICAL
                setPadding(height / 3, 0, height / 3, 0)
                setBackgroundColor(if (i % 2 == 0) Color.rgb(0xF4, 0xF4, 0xF4) else Color.WHITE)
                isClickable = true
                setOnClickListener { reached("Row $i") }
            }
            rows.addView(row, ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, height))
        }
        findViewById<Button>(R.id.draft).setOnClickListener { reached("Draft") }
        findViewById<Button>(R.id.post).setOnClickListener { reached("Post") }
        findViewById<Button>(R.id.fab).setOnClickListener { reached("Add") }
        if (intent.getBooleanExtra("gap", false)) {
            findViewById<View>(R.id.gap).visibility = View.INVISIBLE
            val post = findViewById<Button>(R.id.post)
            post.layoutParams = (post.layoutParams as LinearLayout.LayoutParams).apply { weight = 1f }
        }
        if (intent.getBooleanExtra("bar_clickable", false)) {
            findViewById<View>(R.id.bar).setOnClickListener { reached("bar") }
        }
        val scroll = intent.getIntExtra("scroll", 0)
        if (scroll > 0) {
            val list = findViewById<ScrollView>(R.id.list)
            list.post { list.scrollTo(0, scroll) }
        }
    }

    private fun reached(what: String) {
        last.text = "last: $what"
    }
}
