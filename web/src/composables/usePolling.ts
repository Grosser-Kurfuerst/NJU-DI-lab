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
  /** 轮询启停状态变化回调。 */
  onActiveChange?: (active: boolean) => void
}

/** 计时器接口，便于用假时钟验证轮询生命周期。 */
export interface TimerApi {
  setTimeout(callback: () => void, ms: number): number
  clearTimeout(handle: number): void
}

const globalTimers: TimerApi = {
  setTimeout: (callback, ms) => globalThis.setTimeout(callback, ms) as unknown as number,
  clearTimeout: (handle) => globalThis.clearTimeout(handle),
}

/** 轮询调度器：start 立即拉取一次，之后按数据决定的间隔继续。 */
export interface Poller<T> {
  /** 立即拉取一次并进入轮询。 */
  start(): void
  /** 停止轮询并作废在途响应（不销毁，可在 resume 后继续）。 */
  stop(): void
  /** 依据已加载的数据恢复轮询（刷新、切换筛选、重新打开弹窗）。 */
  resume(data: T): void
  /** 永久销毁（组件卸载）。 */
  dispose(): void
  /** 当前是否处于轮询中。 */
  isActive(): boolean
}

/**
 * 创建轮询调度器：每次拉取带自增序号，过期响应不会覆盖更新的状态；
 * stop 之后不再排程，resume 可重新启动；dispose 后彻底失效。
 */
export function createPoller<T>(options: PollingOptions<T>, timers: TimerApi = globalTimers): Poller<T> {
  let timer: number | null = null
  let ticket = 0
  let disposed = false
  let active = false

  function setActive(next: boolean) {
    if (active === next) return
    active = next
    options.onActiveChange?.(next)
  }

  function clearTimer() {
    if (timer !== null) {
      timers.clearTimeout(timer)
      timer = null
    }
  }

  function schedule(interval: number | null) {
    clearTimer()
    if (disposed || interval === null) {
      setActive(false)
      return
    }
    setActive(true)
    timer = timers.setTimeout(() => {
      timer = null
      void tick()
    }, interval)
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

  function start() {
    if (disposed) return
    clearTimer()
    void tick()
  }

  function stop() {
    ticket += 1
    clearTimer()
    setActive(false)
  }

  function resume(data: T) {
    if (disposed) return
    ticket += 1
    schedule(options.interval(data))
  }

  function dispose() {
    disposed = true
    stop()
  }

  return { start, stop, resume, dispose, isActive: () => active }
}

/**
 * Vue 组合式轮询：数据驱动间隔、卸载自动销毁。
 * 组件内需要「关闭后重新打开继续轮询」时用 stop/resume，不要依赖重新创建。
 */
export function usePolling<T>(options: PollingOptions<T>) {
  const active = ref(false)
  const poller = createPoller<T>({
    ...options,
    onActiveChange: (value) => {
      active.value = value
    },
  })
  onBeforeUnmount(poller.dispose)
  return { active, start: poller.start, stop: poller.stop, resume: poller.resume }
}
