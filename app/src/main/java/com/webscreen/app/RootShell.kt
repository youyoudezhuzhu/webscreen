package com.webscreen.app

import android.content.Context
import android.util.Log
import java.io.File
import java.util.concurrent.TimeUnit

/**
 * Small helpers to talk to the su binary.
 *
 * webscreen itself needs root on the device: it runs `app_process` to start the
 * scrcpy server and reads the display from there.
 *
 * Timeout correctness matters here: if `su` is stuck waiting for the root
 * manager prompt (or the su daemon hangs), the calling thread must get a result
 * within [runRaw]'s timeout instead of blocking forever. The old implementation
 * read stdout *before* checking the timeout, so a hung `su` blocked the caller
 * indefinitely - which in turn left `rootCheckInFlight` set forever and the
 * "start" button permanently disabled.
 */
object RootShell {

    private const val TAG = "webscreen-root"

    const val WORK_DIR = "/data/local/tmp/webscreen"
    const val REMOTE_BINARY = "$WORK_DIR/webscreen"

    private const val MAX_OUTPUT_CHARS = 256 * 1024

    // Absolute paths first: /system/bin is not always part of an app's PATH.
    // The list covers Magisk, KernelSU(-Next), APatch and classic SuperSU.
    private val SU_CANDIDATES = listOf(
        "/system/bin/su",
        "/system/xbin/su",
        "/sbin/su",
        "/debug_ramdisk/su",
        "/data/adb/ksu/bin/su",
        "/data/adb/magisk/su",
        "/data/adb/apd/su",
        "su"
    )

    data class Result(val exitCode: Int, val output: String, val timedOut: Boolean) {
        val ok: Boolean get() = exitCode == 0 && !timedOut
    }

    /** First usable su binary. */
    fun suBinary(): String {
        for (candidate in SU_CANDIDATES) {
            if (!candidate.contains('/')) return candidate
            if (File(candidate).exists()) return candidate
        }
        return "su"
    }

    /** Quote a value so that it survives one round of /bin/sh parsing. */
    fun quote(value: String): String = "'" + value.replace("'", "'\\''") + "'"

    /** Run a list of literal shell tokens through `su -c`. */
    fun run(command: List<String>, timeoutSeconds: Long = 60): Result =
        runRaw(command.joinToString(" ") { quote(it) }, timeoutSeconds)

    /**
     * Run a raw shell script through `su -c`.
     *
     * stdout/stderr are pumped on a dedicated thread *while* we wait for the
     * process, so:
     *  - a command that prints more than the pipe buffer cannot deadlock;
     *  - the timeout is enforced by `waitFor(timeout)` and `destroyForcibly()`
     *    actually happens even if the child never closes stdout.
     */
    fun runRaw(script: String, timeoutSeconds: Long = 60): Result {
        val su = suBinary()
        val process = try {
            ProcessBuilder(listOf(su, "-c", script))
                .redirectErrorStream(true)
                .start()
        } catch (t: Throwable) {
            Log.w(TAG, "cannot start $su: ${t.javaClass.simpleName}: ${t.message}")
            return Result(-1, t.message ?: "cannot start su", false)
        }

        val output = StringBuilder()
        val outputLock = Any()
        val reader = Thread {
            try {
                process.inputStream.bufferedReader().use { input ->
                    val buffer = CharArray(4096)
                    while (true) {
                        val read = input.read(buffer)
                        if (read < 0) break
                        synchronized(outputLock) {
                            if (output.length < MAX_OUTPUT_CHARS) {
                                output.append(buffer, 0, read)
                            }
                        }
                    }
                }
            } catch (_: Throwable) {
                // The process was destroyed on timeout or exited; nothing to do.
            }
        }
        reader.isDaemon = true
        reader.name = "su-reader"
        reader.start()

        val finished = try {
            process.waitFor(timeoutSeconds, TimeUnit.SECONDS)
        } catch (e: InterruptedException) {
            Thread.currentThread().interrupt()
            false
        }

        if (!finished) {
            process.destroyForcibly()
            // The reader must not be able to keep us here: forcibly destroyed
            // processes close their pipes, three seconds is plenty.
            reader.join(3000)
            val partial = synchronized(outputLock) { output.toString() }
            Log.w(TAG, "su timed out after ${timeoutSeconds}s: ${script.take(120)}")
            return Result(-1, partial, true)
        }

        reader.join(3000)
        val code = try {
            process.exitValue()
        } catch (t: Throwable) {
            -1
        }
        val text = synchronized(outputLock) { output.toString() }
        return Result(code, text, false)
    }

    /** True when `su -c id` reports uid=0(root). */
    fun hasRoot(): Boolean {
        val result = run(listOf("id"), timeoutSeconds = 20)
        val output = result.output
        val granted = result.ok && (output.contains("uid=0(") || output.trim().startsWith("uid=0"))
        Log.i(
            TAG,
            "root check: su=${suBinary()} exit=${result.exitCode} timedOut=${result.timedOut} " +
                "granted=$granted out=${output.take(160).trim()}"
        )
        return granted
    }

    /** File name of the webscreen binary shipped inside the apk. */
    fun packagedBinary(context: Context): File =
        File(context.applicationInfo.nativeLibraryDir, "libwebscreen.so")
}
