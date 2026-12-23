package xyz.vandijke.redchef

import android.app.NotificationChannel
import android.app.NotificationManager
import android.os.Build
import android.os.Bundle
import io.flutter.embedding.android.FlutterActivity

class MainActivity : FlutterActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        createNotificationChannel()
    }

    // FCM messages arrive with android.notification.channel_id set to
    // CHANNEL_ID. The channel must exist before a notification is posted on
    // Android 8+, otherwise the system drops or downgrades it.
    private fun createNotificationChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val channel = NotificationChannel(
                CHANNEL_ID,
                "Redchef alerts",
                NotificationManager.IMPORTANCE_HIGH,
            ).apply {
                description = "New posts and activity from Redchef"
            }
            getSystemService(NotificationManager::class.java)
                ?.createNotificationChannel(channel)
        }
    }

    companion object {
        const val CHANNEL_ID = "redchef_notifications"
    }
}
