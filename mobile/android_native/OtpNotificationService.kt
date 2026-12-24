package com.quickdrop.quickdrop_mobile

import android.app.Notification
import android.content.Context
import android.service.notification.NotificationListenerService
import android.service.notification.StatusBarNotification
import org.json.JSONArray
import org.json.JSONObject
import java.io.OutputStreamWriter
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.Executors

class OtpNotificationService : NotificationListenerService() {
    companion object {
        const val PREFS_NAME = "quickdrop_otp_prefs"
        private val executor = Executors.newSingleThreadExecutor()
        @Volatile private var lastCode: String = ""
        @Volatile private var lastSentMs: Long = 0L

        private val keywordRegex = Regex(
            "(?i)\\b(otp|code|verify|verification|passcode|pin|one[- ]?time|login|signin|auth|security|bkash|nagad|rocket|bank|transaction)\\b|ওটিপি|কোড"
        )
        private val digitRegex = Regex("(?<!\\d)(\\d{4,8})(?!\\d)")
    }

    override fun onNotificationPosted(sbn: StatusBarNotification?) {
        if (sbn == null) return
        if (sbn.packageName == packageName) return

        val prefs = getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        if (!prefs.getBoolean("otp_mirror_enabled", false)) return

        val extras = sbn.notification?.extras ?: return
        val title = extras.getCharSequence(Notification.EXTRA_TITLE)?.toString()?.trim() ?: ""
        val text = extras.getCharSequence(Notification.EXTRA_BIG_TEXT)?.toString()?.trim()
            ?: extras.getCharSequence(Notification.EXTRA_TEXT)?.toString()?.trim()
            ?: ""
        val combined = "$title $text".trim()
        if (combined.isEmpty() || !keywordRegex.containsMatchIn(combined)) return

        val match = digitRegex.find(combined) ?: return
        val code = match.groupValues[1]
        val now = System.currentTimeMillis()
        if (code == lastCode && (now - lastSentMs) < 30_000L) return
        lastCode = code
        lastSentMs = now

        val deviceId = prefs.getString("device_id", "") ?: ""
        val pcsRaw = prefs.getString("paired_pcs_json", "[]") ?: "[]"
        if (deviceId.isEmpty()) return

        val preview = if (text.length > 110) text.substring(0, 110) + "..." else text
        val sender = if (title.isNotEmpty()) title else "SMS / App"

        executor.execute {
            try {
                val arr = JSONArray(pcsRaw)
                val payload = JSONObject().apply {
                    put("code", code)
                    put("sender", sender)
                    put("preview", preview)
                }.toString()

                for (i in 0 until arr.length()) {
                    val pc = arr.optJSONObject(i) ?: continue
                    val ip = pc.optString("ip", "")
                    val port = pc.optInt("port", 53317)
                    val token = pc.optString("token", "")
                    if (ip.isEmpty() || token.isEmpty()) continue
                    try {
                        val conn = (URL("http://$ip:$port/api/otp").openConnection() as HttpURLConnection).apply {
                            requestMethod = "POST"
                            connectTimeout = 2000
                            readTimeout = 2500
                            doOutput = true
                            setRequestProperty("Content-Type", "application/json")
                            setRequestProperty("X-Device-ID", deviceId)
                            setRequestProperty("X-Auth-Token", token)
                        }
                        OutputStreamWriter(conn.outputStream).use { it.write(payload) }
                        conn.responseCode
                        conn.disconnect()
                    } catch (_: Exception) {}
                }
            } catch (_: Exception) {}
        }
    }
}
