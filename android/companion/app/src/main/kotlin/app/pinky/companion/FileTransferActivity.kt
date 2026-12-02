package app.pinky.companion

import android.app.Activity
import android.content.ContentValues
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.os.Environment
import android.provider.MediaStore
import android.provider.OpenableColumns
import android.webkit.MimeTypeMap
import android.widget.LinearLayout
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.io.IOException
import java.util.UUID

object FileTransferBridge {
    init { System.loadLibrary("pinkyfiles") }

    @JvmStatic external fun call(input: ByteArray): ByteArray
}

/** The app-owned side of the exchange. Only the person selects or saves a file. */
class FileTransferActivity : Activity() {
    private lateinit var look: Look
    private lateinit var secrets: Secrets
    private var enrollment: String? = null
    private var items = JSONArray()
    private var busy = false
    private var note = ""
    private var requestedId: String? = null
    private var lastSaved: Uri? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        look = Look(this)
        secrets = Secrets(this)
        enrollment = secrets.load(PAIRING)
        requestedId = savedInstanceState?.getString("requestedId")
        lastSaved = savedInstanceState?.getString("lastSaved")?.let(Uri::parse)
        render()
        enrollment?.let { refresh(it) }
    }

    override fun onSaveInstanceState(outState: Bundle) {
        outState.putString("requestedId", requestedId)
        outState.putString("lastSaved", lastSaved?.toString())
        super.onSaveInstanceState(outState)
    }

    private fun render() {
        val column = look.column()
        column.addView(look.header(getString(R.string.file_transfer)), look.matchWrap())
        val group = look.group()
        val config = enrollment
        if (config == null) {
            row(group, R.string.file_import_pairing) { pick(PICK_PAIRING, "application/json") }
        } else {
            row(group, R.string.file_refresh) { refresh(config) }
            val pending = receivableItems()
            if (pending.isNotEmpty()) {
                group.addView(look.row(getString(R.string.file_receive_all, pending.size)) {
                    if (!busy) receiveAll(config, pending)
                }.view, look.matchWrap())
            }
            if (!JSONObject(config).optBoolean("vcorp")) row(group, R.string.file_send) { choose(null) }
            for (i in 0 until items.length()) addItem(group, config, items.getJSONObject(i))
            lastSaved?.let { uri ->
                row(group, R.string.file_save_copy) {
                    try {
                        val name = displayName(uri)
                        startActivityForResult(Intent(Intent.ACTION_CREATE_DOCUMENT).apply {
                            addCategory(Intent.CATEGORY_OPENABLE)
                            type = contentResolver.getType(uri) ?: "application/octet-stream"
                            putExtra(Intent.EXTRA_TITLE, name)
                        }, PLACE_COPY)
                    } catch (e: Exception) {
                        note = e.localizedMessage ?: getString(R.string.file_unavailable)
                        render()
                    }
                }
            }
            row(group, R.string.file_forget_pairing) {
                secrets.forget(PAIRING)
                enrollment = null
                items = JSONArray()
                lastSaved = null
                note = ""
                render()
            }
        }
        column.addView(group, look.matchWrap())
        if (busy) column.addView(look.note(getString(R.string.file_working)), look.matchWrap())
        if (note.isNotEmpty()) column.addView(look.note(note), look.matchWrap())
        look.setScreen(column)
    }

    private fun row(group: LinearLayout, title: Int, action: () -> Unit) {
        group.addView(look.row(getString(title)) { if (!busy) action() }.view, look.matchWrap())
    }

    private fun addItem(group: LinearLayout, config: String, item: JSONObject) {
        val id = item.getString("id")
        val state = item.getString("state")
        val file = item.optJSONObject("file")
        val fromAgent = item.getString("sender") == "agent"
        val name = file?.getString("name")
        val job = item.optString("job")
        if (job.isNotEmpty()) group.addView(look.note("VCorp · $job"), look.matchWrap())
        if (name != null) group.addView(look.note(name), look.matchWrap())
        when {
            state == "ready" && fromAgent && file != null -> row(group, R.string.file_receive) {
                receive(config, id, file)
            }
            state == "waiting" && !fromAgent -> row(group, R.string.file_choose) { choose(id) }
            else -> {
                val title = when (state) {
                    "ready" -> R.string.file_ready
                    "waiting" -> R.string.file_waiting
                    "delivered" -> R.string.file_delivered
                    "cancelled" -> R.string.file_cancelled
                    else -> R.string.file_unavailable
                }
                group.addView(look.note(getString(title)), look.matchWrap())
            }
        }
        if (state == "waiting" || state == "ready") row(group, R.string.file_cancel) {
            work {
                call(config, "cancel", id)
                val list = list(config)
                val done: () -> Unit = { items = list }
                done
            }
        }
    }

    private fun choose(id: String?) {
        requestedId = id
        pick(PICK_FILE, "*/*")
    }

    private fun pick(code: Int, mime: String) {
        startActivityForResult(Intent(Intent.ACTION_OPEN_DOCUMENT).apply {
            addCategory(Intent.CATEGORY_OPENABLE)
            type = mime
        }, code)
    }

    @Deprecated("Used for the system document picker")
    override fun onActivityResult(request: Int, result: Int, data: Intent?) {
        super.onActivityResult(request, result, data)
        val id = requestedId
        if (request == PICK_FILE) requestedId = null
        val uri = data?.data ?: return
        if (result != RESULT_OK) return
        when (request) {
            PICK_PAIRING -> work {
                val config = contentResolver.openInputStream(uri)?.use { input ->
                    val buffer = ByteArray(16 * 1024 + 1)
                    var size = 0
                    while (size < buffer.size) {
                        val n = input.read(buffer, size, buffer.size - size)
                        if (n < 0) break
                        size += n
                    }
                    if (size == buffer.size) throw IOException(getString(R.string.file_unavailable))
                    String(buffer, 0, size, Charsets.UTF_8)
                } ?: throw IOException(getString(R.string.file_unavailable))
                val list = list(config)
                secrets.save(PAIRING, config)
                val done: () -> Unit = { enrollment = config; items = list }
                done
            }
            PICK_FILE -> enrollment?.let { send(it, uri, id) }
            PLACE_COPY -> lastSaved?.let { source ->
                work {
                    val input = contentResolver.openInputStream(source) ?: throw IOException(getString(R.string.file_unavailable))
                    input.use {
                        val output = contentResolver.openOutputStream(uri, "wt") ?: throw IOException(getString(R.string.file_unavailable))
                        output.use { stream -> input.copyTo(stream) }
                    }
                    val done: () -> Unit = { note = getString(R.string.file_delivered) }
                    done
                }
            }
        }
    }

    private fun refresh(config: String) = work {
        val list = list(config)
        val done: () -> Unit = { items = list }
        done
    }

    private fun send(config: String, uri: Uri, id: String?) = work {
        val name = displayName(uri)
        val stage = File.createTempFile("pinky-send-", null, cacheDir)
        try {
            val stream = contentResolver.openInputStream(uri) ?: throw IOException(getString(R.string.file_unavailable))
            stream.use { input ->
                stage.outputStream().use { output ->
                    var size = 0L
                    val buffer = ByteArray(128 * 1024)
                    while (true) {
                        val n = input.read(buffer)
                        if (n < 0) break
                        size += n
                        if (size > (1L shl 30)) throw IOException(getString(R.string.file_too_large))
                        output.write(buffer, 0, n)
                    }
                }
            }
            val target = id ?: (call(config, "new") as JSONObject).getString("id")
            call(config, "upload", target, stage, name)
        } finally {
            stage.delete()
        }
        val list = list(config)
        val done: () -> Unit = { items = list }
        done
    }

    private fun receivableItems(): List<Pair<String, JSONObject>> {
        val out = ArrayList<Pair<String, JSONObject>>()
        for (i in 0 until items.length()) {
            val item = items.getJSONObject(i)
            val file = item.optJSONObject("file") ?: continue
            if (item.getString("sender") == "agent" && item.getString("state") == "ready") {
                out.add(item.getString("id") to file)
            }
        }
        return out
    }

    private fun receive(config: String, id: String, file: JSONObject) = work {
        val saved = receiveOne(config, id, file)
        val list = list(config)
        val done: () -> Unit = { lastSaved = saved; items = list }
        done
    }

    private fun receiveAll(config: String, pending: List<Pair<String, JSONObject>>) = work {
        var lastUri: Uri? = null
        var completed = 0
        try {
            pending.forEachIndexed { index, (id, file) ->
                val label = "${index + 1}/${pending.size} · ${file.getString("name")}"
                runOnUiThread {
                    if (!isDestroyed) {
                        note = label
                        render()
                    }
                }
                lastUri = receiveOne(config, id, file)
                completed++
            }
            val list = list(config)
            val done: () -> Unit = {
                lastUri?.let { lastSaved = it }
                note = ""
                items = list
            }
            done
        } catch (e: Exception) {
            if (completed > 0) {
                val refreshed = runCatching { list(config) }.getOrNull()
                val savedUri = lastUri
                runOnUiThread {
                    if (!isDestroyed) {
                        savedUri?.let { lastSaved = it }
                        refreshed?.let { items = it }
                    }
                }
            }
            throw e
        }
    }

    private fun receiveOne(config: String, id: String, file: JSONObject): Uri {
        val receipts = getSharedPreferences("file-transfer-receipts", MODE_PRIVATE)
        val saved = receipts.getString(id, null)?.let(Uri::parse) ?: run {
            val stage = File(cacheDir, "pinky-receive-${UUID.randomUUID()}")
            try {
                val verified = call(config, "download", id, stage) as JSONObject
                if (listOf("name", "size", "sha256").any { verified.getString(it) != file.getString(it) }) {
                    throw IOException(getString(R.string.file_unavailable))
                }
                val uri = publish(stage, verified.getString("name"))
                if (!receipts.edit().putString(id, uri.toString()).commit()) {
                    throw IOException(getString(R.string.file_unavailable))
                }
                uri
            } finally {
                stage.delete()
            }
        }
        call(config, "ack", id, name = displayName(saved), location = "android-downloads-pinky")
        receipts.edit().remove(id).apply()
        return saved
    }

    private fun publish(stage: File, name: String): Uri {
        val mime = MimeTypeMap.getSingleton().getMimeTypeFromExtension(name.substringAfterLast('.', "").lowercase())
        val values = ContentValues().apply {
            put(MediaStore.MediaColumns.DISPLAY_NAME, name)
            put(MediaStore.MediaColumns.MIME_TYPE, mime ?: "application/octet-stream")
            put(MediaStore.MediaColumns.RELATIVE_PATH, "${Environment.DIRECTORY_DOWNLOADS}/Pinky")
            put(MediaStore.MediaColumns.IS_PENDING, 1)
        }
        val dir = MediaStore.Downloads.getContentUri(MediaStore.VOLUME_EXTERNAL_PRIMARY)
        val uri = contentResolver.insert(dir, values) ?: throw IOException(getString(R.string.file_unavailable))
        try {
            val output = contentResolver.openOutputStream(uri) ?: throw IOException(getString(R.string.file_unavailable))
            output.use { stream -> stage.inputStream().use { it.copyTo(stream) } }
            val ready = ContentValues().apply { put(MediaStore.MediaColumns.IS_PENDING, 0) }
            if (contentResolver.update(uri, ready, null, null) != 1) throw IOException(getString(R.string.file_unavailable))
        } catch (e: Exception) {
            contentResolver.delete(uri, null, null)
            throw e
        }
        return uri
    }

    private fun displayName(uri: Uri): String =
        contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { cursor ->
            if (cursor.moveToFirst()) cursor.getString(0) else null
        } ?: throw IOException(getString(R.string.file_unavailable))

    private fun list(config: String) = call(config, "list") as JSONArray

    private fun call(config: String, op: String, id: String? = null, path: File? = null,
                     name: String? = null, location: String? = null): Any {
        val request = JSONObject().put("enrollment", JSONObject(config)).put("op", op)
            .put("id", id).put("path", path?.absolutePath ?: location).put("name", name)
        val reply = JSONObject(FileTransferBridge.call(request.toString().toByteArray(Charsets.UTF_8)).toString(Charsets.UTF_8))
        if (reply.has("error")) throw IOException(reply.getString("error"))
        return reply.get("result")
    }

    private fun work(op: () -> (() -> Unit)) {
        if (busy) return
        busy = true
        note = ""
        render()
        Thread {
            val result = runCatching { op() }
            runOnUiThread {
                if (isDestroyed) return@runOnUiThread
                busy = false
                result.onSuccess { it() }.onFailure { note = it.localizedMessage ?: getString(R.string.file_unavailable) }
                render()
            }
        }.start()
    }

    companion object {
        private const val PAIRING = "file-transfer"
        private const val PICK_PAIRING = 1
        private const val PICK_FILE = 2
        private const val PLACE_COPY = 3
    }
}
