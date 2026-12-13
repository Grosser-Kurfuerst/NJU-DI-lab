import { onBeforeUnmount, ref } from 'vue'

/** 轮询配置：间隔由每次拿到的数据决定，返回 null 表示停止。 */
export interface PollingOptions<T> {
  /** 拉取一次数据。 */
  fetcher: () => Promise<T>
  /** 依据最新数据决定下次轮询间隔（毫秒）；返回 null 表示已无待完成项。 */
  interval: (data: T) => number | null
  /** 拿到新数据后的回调（不得抛错）。 */
  onData: (data: T) => void
  /** 单次拉取失败回调。 */
  onError?: (error: unknown) => void
  /** 立即执行一次并开始计时（默认 true）。 */
  immediate?: boolean
}

/**
 * 数据驱动的自动轮询：只在数据判定仍需等待时继续，卸载自动清理。
 * 每次拉取带自增序号，过期响应不会覆盖更新的状态；stop 之后再发起的请求同样被丢弃。
 */
export function usePolling<T>(options: PollingOptions<T>) {
  const active = ref(false)
  let timer: ReturnType<typeof setTimeout> | null = null
  let ticket = 0
  let disposed = false

  function clearTimer() {
    if (timer !== null) {
      clearTimeout(timer)
      timer = null
    }
  }

  function schedule(interval: number | null) {
    clearTimer()
    active.value = !disposed && interval !== null
    if (!active.value) return
    timer = setTimeout(tick, interval as number)
  }

  async function tick() {
    const current = ++ticket
    try {
      const data = await options.fetcher()
      if (disposed || current !== ticket) return
      options.onData(data)
      schedule(options.interval(data))
    } catch (error) {
      if (disposed || current !== ticket) return
      options.onError?.(error)
      schedule(null)
    }
  }

  /**
   * 依据已加载的数据恢复轮询（刷新或切换筛选后由首次加载结果驱动）。
   * 会作废在途请求，避免旧筛选的响应覆盖新列表。
   */
  function resume(data: T) {
    if (disposed) return
    ticket += 1
    schedule(options.interval(data))
  }

  /** 立即拉取一次并进入轮询。 */
  function start() {
    disposed = false
    clearTimer()
    void tick()
  }

  /** 停止轮询并丢弃在途响应。 */
  function stop() {
    disposed = true
    ticket += 1
    clearTimer()
    active.value = false
  }

  onBeforeUnmount(stop)
  return { active, start, stop, resume }
}
