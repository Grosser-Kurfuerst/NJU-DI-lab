<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'
import axios from 'axios'
import { ElMessage } from 'element-plus'
import { Connection } from '@element-plus/icons-vue'
import { pingClickHouse } from '@/api/judge'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import type { ClickHousePingResult } from '@/api/types'

const props = withDefaults(
  defineProps<{
    experimentId?: number
    defaultDatabase?: string
    defaultUsername?: string
    compact?: boolean
  }>(),
  { defaultDatabase: 'default', defaultUsername: 'default', compact: false },
)

const emit = defineEmits<{
  /** 预检通过后回传凭据，供提交表单复用。 */
  (e: 'passed', value: { database: string; username: string; password: string }): void
}>()

const database = ref(props.defaultDatabase)
const username = ref(props.defaultUsername)
const password = ref('')
const result = ref<ClickHousePingResult | null>(null)
const pinging = ref(false)
const cooldown = ref(0)
let cooldownTimer: number | undefined

function startCooldown(seconds: number) {
  cooldown.value = seconds
  window.clearInterval(cooldownTimer)
  cooldownTimer = window.setInterval(() => {
    cooldown.value -= 1
    if (cooldown.value <= 0) {
      window.clearInterval(cooldownTimer)
      cooldown.value = 0
    }
  }, 1000)
}

const buttonText = computed(() => {
  if (pinging.value) return '预检中…'
  if (cooldown.value > 0) return `${cooldown.value}s 后可重试`
  return '预检 ClickHouse'
})

const stageLabel = computed(() => {
  switch (result.value?.stage) {
    case 'CONNECT':
      return '连通性'
    case 'AUTH':
      return '认证'
    case 'TABLES':
      return '表名核对'
    default:
      return ''
  }
})

const missingHint = computed(() => {
  const missing = result.value?.missing_tables ?? []
  if (missing.length === 0) return ''
  return `缺失 ${missing.length} 张表：${missing.join('、')}`
})

async function ping() {
  if (pinging.value || cooldown.value > 0) return
  if (!database.value.trim() || !username.value.trim()) {
    ElMessage.error('请填写 ClickHouse 数据库名与用户名')
    return
  }
  pinging.value = true
  result.value = null
  try {
    result.value = await pingClickHouse({
      database: database.value.trim(),
      username: username.value.trim(),
      password: password.value,
      experiment_id: props.experimentId,
    })
    if (result.value.ok) {
      ElMessage.success(result.value.stage === 'TABLES' ? '预检通过，表名核对完成' : '预检通过，ClickHouse 可访问')
      emit('passed', {
        database: database.value.trim(),
        username: username.value.trim(),
        password: password.value,
      })
    }
  } catch (error) {
    if (isForbiddenHandled(error)) return
    if (axios.isAxiosError(error) && error.response?.status === 429) {
      ElMessage.warning('预检请求过于频繁，请 3 秒后重试')
      return
    }
    ElMessage.error(errorMessage(error))
  } finally {
    // 后端窗口在请求一发出就被消耗，因此无论成功失败都同步 3s 倒计时。
    startCooldown(3)
    pinging.value = false
  }
}

onUnmounted(() => window.clearInterval(cooldownTimer))
</script>

<template>
  <div class="ch-ping" :class="{ compact }">
    <div class="ch-ping-form">
      <el-input v-model="database" placeholder="ClickHouse 数据库" class="ch-input" />
      <el-input v-model="username" placeholder="用户名" class="ch-input" />
      <el-input v-model="password" type="password" show-password placeholder="密码" class="ch-input" />
      <el-button type="primary" plain :icon="Connection" :loading="pinging" :disabled="cooldown > 0" @click="ping">
        {{ buttonText }}
      </el-button>
    </div>

    <div v-if="result" class="ch-ping-result" :class="result.ok ? 'ok' : 'bad'">
      <div class="ch-ping-head">
        <span class="ch-ping-stage">{{ result.ok ? '预检通过' : '预检失败' }} · {{ stageLabel }}</span>
        <span v-if="result.version" class="ch-ping-meta mono">v{{ result.version }}</span>
        <span v-if="result.stage === 'TABLES'" class="ch-ping-meta">
          命中 {{ result.matched_count }}/{{ result.total_expected }} 张预期表
        </span>
      </div>
      <p v-if="missingHint" class="ch-ping-line">{{ missingHint }}</p>
      <p v-if="result.message" class="ch-ping-line mono">{{ result.message }}</p>
      <p v-if="result.hint" class="ch-ping-line hint">{{ result.hint }}</p>
    </div>
  </div>
</template>

<style scoped>
.ch-ping {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.ch-ping-form {
  display: grid;
  grid-template-columns: 1.1fr 1fr 1fr auto;
  gap: 8px;
}

.ch-ping.compact .ch-ping-form {
  grid-template-columns: 1fr 1fr;
}

.ch-input :deep(.el-input__inner) {
  font-family: var(--font-mono);
  font-size: 12.5px;
}

.ch-ping-result {
  padding: 10px 12px;
  border-radius: 8px;
  border: 1px solid var(--line-subtle);
  background: var(--surface-subtle);
  font-size: 12.5px;
}

.ch-ping-result.ok {
  border-color: #bbf7d0;
  background: #f0fdf4;
}

.ch-ping-result.bad {
  border-color: #fecaca;
  background: #fef2f2;
}

.ch-ping-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
  margin-bottom: 4px;
}

.ch-ping-stage {
  font-weight: 650;
  color: var(--ink-primary);
}

.ch-ping-meta {
  color: var(--ink-muted);
}

.ch-ping-line {
  margin: 2px 0 0;
  color: var(--ink-secondary);
  word-break: break-all;
}

.ch-ping-line.hint {
  color: #b45309;
}

@media (max-width: 768px) {
  .ch-ping-form {
    grid-template-columns: 1fr;
  }
}
</style>
