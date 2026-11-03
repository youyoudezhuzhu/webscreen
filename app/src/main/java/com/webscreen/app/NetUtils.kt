package com.webscreen.app

import java.net.Inet4Address
import java.net.NetworkInterface

object NetUtils {

    /** Best guess of the LAN address other devices can reach this phone at. */
    fun localIpAddress(): String? {
        val candidates = ArrayList<Pair<String, String>>() // (name, address)
        try {
            val interfaces = NetworkInterface.getNetworkInterfaces() ?: return null
            for (nif in interfaces) {
                if (!nif.isUp || nif.isLoopback) continue
                for (address in nif.inetAddresses) {
                    if (address is Inet4Address && !address.isLoopbackAddress && address.isSiteLocalAddress) {
                        candidates.add(Pair(nif.name, address.hostAddress ?: continue))
                    }
                }
            }
        } catch (e: Exception) {
            return null
        }
        // prefer the usual Wi-Fi interface
        for (preferred in listOf("wlan0", "wlan1", "ap0", "eth0")) {
            for (candidate in candidates) {
                if (candidate.first == preferred) return candidate.second
            }
        }
        return candidates.firstOrNull()?.second
    }

    fun addressFor(port: Int): String {
        val ip = localIpAddress() ?: return "http://<手机IP>:$port"
        return "http://$ip:$port"
    }

    fun consoleUrl(port: Int): String = "${addressFor(port)}/console"

    /** All non-loopback IPv4 addresses, for the diagnostics report. */
    fun allAddresses(): List<String> {
        val out = ArrayList<String>()
        try {
            val interfaces = NetworkInterface.getNetworkInterfaces() ?: return out
            for (nif in interfaces) {
                if (!nif.isUp || nif.isLoopback) continue
                for (address in nif.inetAddresses) {
                    if (address is Inet4Address && !address.isLoopbackAddress) {
                        val host = address.hostAddress ?: continue
                        out.add("${nif.name}: $host")
                    }
                }
            }
        } catch (_: Exception) {
        }
        return out
    }
}
