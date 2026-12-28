package com.quickdrop.quickdrop_mobile

import android.content.ClipData
import android.content.ClipboardManager
import android.content.ContentUris
import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.media.MediaMetadataRetriever
import android.media.ThumbnailUtils
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.MediaStore
import android.provider.OpenableColumns
import android.provider.Settings
import android.util.Size
import android.webkit.MimeTypeMap
import androidx.core.content.FileProvider
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.MethodChannel
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileOutputStream
import java.util.concurrent.Executors

class MainActivity : FlutterActivity() {
    private val channelName = "com.quickdrop.lan/native"
    private var methodChannel: MethodChannel? = null
    private var pendingShare: Map<String, Any>? = null
    private val thumbExecutor = Executors.newFixedThreadPool(2)

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        val ch = MethodChannel(flutterEngine.dartExecutor.binaryMessenger, channelName)
        methodChannel = ch

        ch.setMethodCallHandler { call, result ->
            when (call.method) {
                "getDeviceInfo" -> {
                    result.success(getNativeDeviceInfo())
                }
                "getSharedPayload" -> {
                    val data = pendingShare
                    pendingShare = null
                    result.success(data)
                }
                "openFile" -> {
                    val path = call.argument<String>("path") ?: ""
                    result.success(openFileNative(path))
                }
                "openFolder" -> {
                    val path = call.argument<String>("path") ?: ""
                    result.success(openFolderNative(path))
                }
                "getClipboardImage" -> {
                    result.success(readClipboardImageBytes())
                }
                "setClipboardImage" -> {
                    val path = call.argument<String>("path") ?: ""
                    result.success(writeClipboardImageFromFile(path))
                }
                "openUrl" -> {
                    val url = call.argument<String>("url") ?: ""
                    result.success(openUrlNative(url))
                }
                "startBackgroundService" -> {
                    try {
                        QuickDropBackgroundService.start(applicationContext)
                        result.success(true)
                    } catch (_: Exception) { result.success(false) }
                }
                "stopBackgroundService" -> {
                    try {
                        QuickDropBackgroundService.stop(applicationContext)
                        result.success(true)
                    } catch (_: Exception) { result.success(false) }
                }
                "queryGalleryMedia" -> {
                    val isVideo = call.argument<Boolean>("isVideo") ?: false
                    val limit = call.argument<Int>("limit") ?: 180
                    thumbExecutor.execute {
                        val items = queryGalleryMedia(isVideo, limit)
                        runOnUiThread { result.success(items) }
                    }
                }
                "getMicroThumbnail" -> {
                    val path = call.argument<String>("path") ?: ""
                    val isVideo = call.argument<Boolean>("isVideo") ?: false
                    val mediaId = (call.argument<Number>("mediaId")?.toLong()) ?: 0L
                    val hd = call.argument<Boolean>("hd") ?: false
                    thumbExecutor.execute {
                        val bytes = generateMicroThumbnail(path, isVideo, mediaId, hd)
                        runOnUiThread { result.success(bytes) }
                    }
                }
                else -> result.notImplemented()
            }
        }
        handleIncomingIntent(intent, notifyFlutter = false)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handleIncomingIntent(intent, notifyFlutter = true)
    }

    private fun handleIncomingIntent(intent: Intent?, notifyFlutter: Boolean) {
        if (intent == null) return
        val action = intent.action ?: return
        if (action != Intent.ACTION_SEND && action != Intent.ACTION_SEND_MULTIPLE) return

        val files = mutableListOf<String>()
        var sharedText: String? = null

        if (action == Intent.ACTION_SEND) {
            val uri = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                intent.getParcelableExtra(Intent.EXTRA_STREAM, Uri::class.java)
            } else {
                @Suppress("DEPRECATION")
                intent.getParcelableExtra(Intent.EXTRA_STREAM)
            }
            if (uri != null) {
                copyUriToCache(uri)?.let { files.add(it) }
            } else {
                sharedText = intent.getStringExtra(Intent.EXTRA_TEXT)
            }
        } else if (action == Intent.ACTION_SEND_MULTIPLE) {
            val uris = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM, Uri::class.java)
            } else {
                @Suppress("DEPRECATION")
                intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM)
            }
            uris?.forEach { uri ->
                copyUriToCache(uri)?.let { files.add(it) }
            }
        }

        if (files.isEmpty() && sharedText.isNullOrBlank()) return
        val payload = hashMapOf<String, Any>(
            "files" to files,
            "text" to (sharedText ?: "")
        )
        if (notifyFlutter && methodChannel != null) {
            methodChannel?.invokeMethod("onShareReceived", payload)
        } else {
            pendingShare = payload
        }
    }

    private fun copyUriToCache(uri: Uri): String? {
        return try {
            var fileName = "shared_${System.currentTimeMillis()}"
            contentResolver.query(uri, null, null, null, null)?.use { cursor ->
                val nameIdx = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                if (cursor.moveToFirst() && nameIdx >= 0) {
                    val queried = cursor.getString(nameIdx)
                    if (!queried.isNullOrBlank()) fileName = queried
                }
            }
            val safeName = fileName.replace(Regex("[^a-zA-Z0-9._ -]"), "_")
            val outDir = File(cacheDir, "shared_in")
            if (!outDir.exists()) outDir.mkdirs()
            val outFile = File(outDir, safeName)
            contentResolver.openInputStream(uri)?.use { input ->
                FileOutputStream(outFile).use { output ->
                    input.copyTo(output)
                }
            }
            outFile.absolutePath
        } catch (_: Exception) {
            null
        }
    }

    private fun openFileNative(path: String): Boolean {
        return try {
            val file = File(path)
            if (!file.exists()) return false
            val uri = FileProvider.getUriForFile(this, "${applicationContext.packageName}.fileprovider", file)
            val ext = file.extension.lowercase()
            val mime = MimeTypeMap.getSingleton().getMimeTypeFromExtension(ext) ?: "*/*"
            val viewIntent = Intent(Intent.ACTION_VIEW).apply {
                setDataAndType(uri, mime)
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            }
            startActivity(Intent.createChooser(viewIntent, "Open with"))
            true
        } catch (_: Exception) {
            false
        }
    }

    private fun openFolderNative(path: String): Boolean {
        return try {
            val f = File(path)
            val dir = if (f.isDirectory) f else f.parentFile ?: return false
            val uri = FileProvider.getUriForFile(this, "${applicationContext.packageName}.fileprovider", dir)
            val intent = Intent(Intent.ACTION_VIEW).apply {
                setDataAndType(uri, "resource/folder")
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            }
            startActivity(Intent.createChooser(intent, "Open folder"))
            true
        } catch (_: Exception) {
            false
        }
    }

    private fun readClipboardImageBytes(): ByteArray? {
        return try {
            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
            val clip = cm.primaryClip ?: return null
            if (clip.itemCount == 0) return null
            val uri = clip.getItemAt(0).uri ?: return null
            val mime = contentResolver.getType(uri) ?: ""
            if (!mime.startsWith("image/")) return null
            contentResolver.openInputStream(uri)?.use { input ->
                val bmp = BitmapFactory.decodeStream(input) ?: return null
                val out = ByteArrayOutputStream()
                bmp.compress(Bitmap.CompressFormat.PNG, 95, out)
                bmp.recycle()
                out.toByteArray()
            }
        } catch (_: Exception) {
            null
        }
    }

    private fun writeClipboardImageFromFile(path: String): Boolean {
        return try {
            val file = File(path)
            if (!file.exists()) return false
            val uri = FileProvider.getUriForFile(this, "${applicationContext.packageName}.fileprovider", file)
            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
            val clip = ClipData.newUri(contentResolver, "QuickDrop Image", uri)
            cm.setPrimaryClip(clip)
            true
        } catch (_: Exception) {
            false
        }
    }

    private fun openUrlNative(url: String): Boolean {
        return try {
            val trimmed = url.trim()
            if (!trimmed.startsWith("http://") && !trimmed.startsWith("https://")) return false
            val i = Intent(Intent.ACTION_VIEW, Uri.parse(trimmed)).apply {
                addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            }
            startActivity(i)
            true
        } catch (_: Exception) { false }
    }

    private fun queryGalleryMedia(isVideo: Boolean, limit: Int): List<Map<String, Any>> {
        val out = ArrayList<Map<String, Any>>()
        try {
            val uri = if (isVideo) {
                MediaStore.Video.Media.EXTERNAL_CONTENT_URI
            } else {
                MediaStore.Images.Media.EXTERNAL_CONTENT_URI
            }
            val projection = arrayOf(
                MediaStore.MediaColumns._ID,
                MediaStore.MediaColumns.DATA,
                MediaStore.MediaColumns.SIZE,
                MediaStore.MediaColumns.DATE_MODIFIED
            )
            val sortOrder = "${MediaStore.MediaColumns.DATE_MODIFIED} DESC"
            contentResolver.query(uri, projection, null, null, sortOrder)?.use { cursor ->
                val idCol = cursor.getColumnIndex(MediaStore.MediaColumns._ID)
                val dataCol = cursor.getColumnIndex(MediaStore.MediaColumns.DATA)
                val sizeCol = cursor.getColumnIndex(MediaStore.MediaColumns.SIZE)
                val modCol = cursor.getColumnIndex(MediaStore.MediaColumns.DATE_MODIFIED)
                while (cursor.moveToNext() && out.size < limit) {
                    val path = if (dataCol >= 0) cursor.getString(dataCol) else null
                    if (path.isNullOrEmpty()) continue
                    val size = if (sizeCol >= 0) cursor.getLong(sizeCol) else 0L
                    if (size <= 0L) continue
                    val id = if (idCol >= 0) cursor.getLong(idCol) else 0L
                    val modMs = if (modCol >= 0) cursor.getLong(modCol) * 1000L else 0L
                    out.add(
                        mapOf(
                            "id" to id,
                            "path" to path,
                            "size" to size,
                            "modifiedMs" to modMs
                        )
                    )
                }
            }
        } catch (_: Exception) {}
        return out
    }

    private fun generateMicroThumbnail(path: String, isVideo: Boolean, mediaId: Long = 0L, hd: Boolean = false): ByteArray? {
        return try {
            val targetPx = if (hd) 720 else 384
            val jpegQuality = if (hd) 88 else 84
            var bmp: Bitmap? = null
            // 1. Fastest path (Android 10+): hardware-cached MediaStore thumbnail (crisp 384px grid / 720px HD preview)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q && mediaId > 0L) {
                try {
                    val baseUri = if (isVideo) {
                        MediaStore.Video.Media.EXTERNAL_CONTENT_URI
                    } else {
                        MediaStore.Images.Media.EXTERNAL_CONTENT_URI
                    }
                    val itemUri = ContentUris.withAppendedId(baseUri, mediaId)
                    bmp = contentResolver.loadThumbnail(itemUri, Size(targetPx, targetPx), null)
                } catch (_: Throwable) {
                    bmp = null
                }
            }
            // 2. Fallback paths when MediaStore cache misses or mediaId is unavailable
            if (bmp == null) {
                val f = File(path)
                if (!f.exists() || !f.isFile) return null
                if (isVideo) {
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                        try {
                            bmp = ThumbnailUtils.createVideoThumbnail(f, Size(targetPx, targetPx), null)
                        } catch (_: Throwable) {}
                    } else {
                        @Suppress("DEPRECATION")
                        try {
                            bmp = ThumbnailUtils.createVideoThumbnail(path, MediaStore.Video.Thumbnails.MINI_KIND)
                        } catch (_: Throwable) {}
                    }
                    if (bmp == null) {
                        val retriever = MediaMetadataRetriever()
                        try {
                            retriever.setDataSource(path)
                            bmp = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O_MR1) {
                                retriever.getScaledFrameAtTime(1000000L, MediaMetadataRetriever.OPTION_CLOSEST_SYNC, targetPx, targetPx)
                                    ?: retriever.getScaledFrameAtTime(0L, MediaMetadataRetriever.OPTION_CLOSEST_SYNC, targetPx, targetPx)
                            } else {
                                retriever.getFrameAtTime(1000000L, MediaMetadataRetriever.OPTION_CLOSEST_SYNC)
                                    ?: retriever.getFrameAtTime(0L, MediaMetadataRetriever.OPTION_CLOSEST_SYNC)
                            }
                        } catch (_: Throwable) {
                        } finally {
                            try { retriever.release() } catch (_: Throwable) {}
                        }
                    }
                } else {
                    val opts = BitmapFactory.Options().apply { inJustDecodeBounds = true }
                    BitmapFactory.decodeFile(path, opts)
                    var sample = 1
                    val maxDim = maxOf(opts.outWidth, opts.outHeight)
                    while (maxDim / (sample * 2) >= targetPx) {
                        sample *= 2
                    }
                    val decOpts = BitmapFactory.Options().apply {
                        inSampleSize = sample
                        inPreferredConfig = Bitmap.Config.RGB_565
                    }
                    bmp = BitmapFactory.decodeFile(path, decOpts)
                }
            }
            if (bmp == null) return null
            val w = bmp.width
            val h = bmp.height
            val scaled = if (w > targetPx || h > targetPx) {
                val ratio = minOf(targetPx.toFloat() / w, targetPx.toFloat() / h)
                Bitmap.createScaledBitmap(bmp, maxOf(1, (w * ratio).toInt()), maxOf(1, (h * ratio).toInt()), true)
            } else {
                bmp
            }
            val out = ByteArrayOutputStream()
            scaled.compress(Bitmap.CompressFormat.JPEG, jpegQuality, out)
            if (scaled !== bmp) scaled.recycle()
            bmp.recycle()
            out.toByteArray()
        } catch (_: Throwable) {
            null
        }
    }

    private fun getNativeDeviceInfo(): Map<String, String> {
        val androidId = try {
            Settings.Secure.getString(contentResolver, Settings.Secure.ANDROID_ID) ?: ""
        } catch (_: Exception) {
            ""
        }
        val devName = try {
            val globalName = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N_MR1) {
                Settings.Global.getString(contentResolver, Settings.Global.DEVICE_NAME)
            } else null
            val btName = Settings.Secure.getString(contentResolver, "bluetooth_name")
            val candidate = listOfNotNull(globalName, btName).firstOrNull { it.isNotBlank() }
            if (!candidate.isNullOrBlank()) {
                candidate.trim()
            } else {
                val mfg = Build.MANUFACTURER?.trim() ?: ""
                val model = Build.MODEL?.trim() ?: "Android Phone"
                if (model.startsWith(mfg, ignoreCase = true)) model else "$mfg $model".trim()
            }
        } catch (_: Exception) {
            Build.MODEL ?: "Android Phone"
        }
        return hashMapOf(
            "device_id" to if (androidId.isNotBlank()) "android-$androidId" else "",
            "device_name" to devName
        )
    }
}
