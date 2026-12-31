package dev.nexus.localclient

import android.content.Context
import android.content.Intent

internal fun v2Request(context: Context, key: String): Intent =
    Intent(context, TunnelService::class.java).setAction("v2").putExtra("v2-key", key)

internal class V2Failure(val code: Int) : Exception()

internal object V2Connection {
    /** A subscription line refused by its panel means the plan, not an invitation. */
    fun error(code: Int, subscription: Boolean) =
        if (subscription && code == 3) "节点没有放行这台设备，可能套餐到期或流量用完了。续费后更新订阅再试" else error(code)

    fun error(code: Int) = when (code) {
        1 -> "节点配置无效，请检查连接参数"
        2 -> "节点证书验证失败。请核对节点地址和系统时间，或联系邀请人"
        3 -> "设备认证失败，授权可能已撤销或到期，请联系节点管理员"
        4 -> "节点资源暂时不足，请稍后重试"
        5 -> "节点无法访问目标地址，请检查目标或节点策略"
        6 -> "和节点的连接中断了，正在自动重试"
        7 -> "请求可能已经送达，请先确认结果"
        else -> "连接失败，请重试"
    }

    fun retry(code: Int) = code == 4 || code == 6

    /** One failed try usually recovers on the next; until a second fails, the page just says 正在连接. */
    fun quiet(code: Int, failures: Int) = retry(code) && failures < 2
}
