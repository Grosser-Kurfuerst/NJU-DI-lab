<script setup lang="ts">
import { computed, onUnmounted, reactive, ref, watch } from 'vue'
import axios from 'axios'
import { ElMessage } from 'element-plus'
import { Connection } from '@element-plus/icons-vue'
import { pingClickHouse } from '@/api/judge'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { buildPingRequest, isStaleResponse, pingView, sameCredentials } from '@/utils/clickHousePing'
import type { ClickHouseCredentials, ClickHousePingResult } from '@/api/types'

const props = withDefaults(
  defineProps<{
    experimentId?: number
    /** 共享凭据：传入时由父组件持有并双向同步，未传入时组件内部维护。 */
    credentials?: ClickHouseCredentials
    compact?: boolean
    disabled?: boolean
  }>(),
  { compact: false, disabled: false },
)

const emit = defineEmits<{
  'update:credentials': [ClickHouseCredentials]
}>()

// MyEnv 入口不传 credentials，使用组件内部状态；SubmitDialog 入口与提交表单共享同一份对象。
const localCredentials = reactive<ClickHouseCredentials>({
  database: 'default',
  username: 'default',
  password: '',
})

const current = computed<ClickHouseCredentials>(() => props.credentials ?? localCredentials)

const result = ref<ClickHousePingResult | null>(null)
// 当前展示结果对应的凭据快照；凭据一旦变化即失效，避免显示过期成功态。
const resultCredentials = ref<ClickHouseCredentials | null>(null)
const pinging = ref(false)
const cooldown = ref(0)
let cooldownTimer: number | undefined

function updateCredential(field: keyof ClickHouseCredentials, value: string) {
  if (props.disabled) return
  const next: ClickHouseCredentials = { ...current.value, [field]: value }
  if (props.credentials) emit('update:credentials', next)
  else Object.assign(localCredentials, next)
}

// 唯一的凭据变化入口：本地输入与父组件重置（重开弹窗）都会失效旧预检结果。
watch(
  current,
  (next) => {
    if (resultCredentials.value && !sameCredentials(next, resultCredentials.value)) {
      result.value = null
      resultCredentials.value = null
    }
  },
  { deep: true },
)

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

const view = computed(() => pingView(result.value))
const missingTables = computed(() => result.value?.missing_tables ?? [])
const resultState = computed(() => view.value.state)

async function ping() {
  if (props.disabled || pinging.value || cooldown.value > 0) return
  const snapshot: ClickHouseCredentials = { ...current.value }
  if (!snapshot.database.trim() || !snapshot.username.trim()) {
    ElMessage.error('请填写 ClickHouse 数据库名与用户名')
    return
  }
  pinging.value = true
  result.value = null
  resultCredentials.value = null
  try {
    const response = await pingClickHouse(buildPingRequest(props.experimentId, snapshot))
    // 等待期间学生改过凭据时丢弃旧响应，绝不覆盖当前输入。
    if (isStaleResponse(snapshot, current.value)) return
    result.value = response
    resultCredentials.value = snapshot
    if (!response.ok) return
    if (pingView(response).state === 'warn') {
      ElMessage.warning(
        `预检通过但缺少 ${response.missing_tables!.length} 张预期表（命中 ${response.matched_count}/${response.total_expected}）`,
      )
      return
    }
    ElMessage.success(response.stage === 'TABLES' ? '预检通过，表名核对完成' : '预检通过，ClickHouse 可访问')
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
      <el-input
        :model-value="current.database"
        placeholder="ClickHouse 数据库"
        class="ch-input"
        :disabled="disabled"
        @update:model-value="updateCredential('database', $event)"
      />
      <el-input
        :model-value="current.username"
        placeholder="用户名"
        class="ch-input"
        :disabled="disabled"
        @update:model-value="updateCredential('username', $event)"
      />
      <el-input
        :model-value="current.password"
        type="password"
        show-password
        placeholder="密码"
        class="ch-input"
        :disabled="disabled"
        @update:model-value="updateCredential('password', $event)"
      />
      <el-button
        type="primary"
        plain
        :icon="Connection"
        :loading="pinging"
        :disabled="disabled || cooldown > 0"
        @click="ping"
      >
        {{ buttonText }}
      </el-button>
    </div>

    <p class="ch-ping-account-tip">
      评测请使用仅授予所需 SELECT 权限、且未固定 readonly 的专用账号（参见「学生使用指南」）。
    </p>

    <div v-if="result" class="ch-ping-result" :class="resultState">
      <div class="ch-ping-head">
        <span class="ch-ping-stage">{{ view.title }} · {{ stageLabel }}</span>
        <span v-if="result.version" class="ch-ping-meta mono">v{{ result.version }}</span>
        <span v-if="result.stage === 'TABLES'" class="ch-ping-meta">
          命中 {{ result.matched_count }}/{{ result.total_expected }} 张预期表
        </span>
      </div>
      <p v-if="missingTables.length" class="ch-ping-line warn-line">{{ view.missingText }}</p>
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

.ch-ping-result.warn {
  border-color: #fde68a;
  background: #fffbeb;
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

.ch-ping-line.warn-line {
  color: #b45309;
}

.ch-ping-line.hint {
  color: #b45309;
}

@media (max-width: 768px) {
  .ch-ping-form {
    grid-template-columns: 1fr;
  }
}

.ch-ping-account-tip {
  margin: 6px 0 0;
  font-size: 12px;
  color: var(--ink-muted);
  line-height: 1.5;
}
</style>
