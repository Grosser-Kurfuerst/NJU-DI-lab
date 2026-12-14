<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import {
  CopyDocument,
  Hide,
  RefreshLeft,
  VideoPause,
  VideoPlay,
  View,
  WarningFilled,
} from '@element-plus/icons-vue'
import { myEnv, provisionEnv, resetEnv, startEnv, stopEnv } from '@/api/env'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { copyText } from '@/utils/clipboard'
import PortMappingTable from '@/components/PortMappingTable.vue'
import ChPingButton from '@/components/ChPingButton.vue'
import type { MyEnvView } from '@/api/types'

const view = ref<MyEnvView | null>(null)
const loading = ref(true)
const working = ref(false)
const showPassword = ref(false)
let pollTimer: number | undefined

const state = computed(() => view.value?.state)
const managed = computed(() => view.value?.state === 'MANAGED')
const staticMode = computed(() => view.value?.state === 'STATIC')
const failedProvision = computed(
  () =>
    managed.value &&
    view.value?.status === 'PROVISIONING' &&
    Boolean(view.value?.last_error),
)
const failedReset = computed(
  () =>
    managed.value &&
    view.value?.status === 'RESETTING' &&
    Boolean(view.value?.last_error),
)
// 托管容器运行中或静态模式下可做 ClickHouse 连通性预检（不关联具体实验）。
const canPingClickHouse = computed(
  () =>
    (managed.value && view.value?.status === 'RUNNING') ||
    staticMode.value,
)
const busyState = computed(
  () =>
    managed.value &&
    (view.value?.status === 'PROVISIONING' || view.value?.status === 'RESETTING') &&
    !view.value?.last_error,
)

const statusMap: Record<string, { label: string; type: 'success' | 'info' | 'warning' | 'danger' }> = {
  RUNNING: { label: '运行中', type: 'success' },
  STOPPED: { label: '已停止', type: 'info' },
  PROVISIONING: { label: '开通中', type: 'warning' },
  RESETTING: { label: '重置中', type: 'warning' },
  ERROR: { label: '异常', type: 'danger' },
  STATIC_ONLY: { label: '待开通', type: 'info' },
}
const statusInfo = computed(() => {
  if (failedProvision.value) return { label: '开通失败', type: 'danger' as const }
  if (failedReset.value) return { label: '重置失败', type: 'danger' as const }
  return statusMap[view.value?.status ?? ''] ?? { label: view.value?.status ?? '-', type: 'info' as const }
})

function schedulePoll() {
  window.clearTimeout(pollTimer)
  if (busyState.value) {
    pollTimer = window.setTimeout(load, 2000)
  }
}

async function load() {
  try {
    view.value = await myEnv()
    schedulePoll()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

async function provision() {
  working.value = true
  try {
    view.value = await provisionEnv()
    ElMessage.success(view.value.status === 'RUNNING' ? '实验环境已开通' : '开通任务已提交')
    schedulePoll()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
    await load()
  } finally {
    working.value = false
  }
}

async function togglePower(action: 'start' | 'stop') {
  working.value = true
  try {
    if (action === 'start') await startEnv()
    else await stopEnv()
    await load()
    ElMessage.success(action === 'start' ? '已启动' : '已停止')
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    working.value = false
  }
}

async function reset() {
  if (!view.value?.group_name) return
  let confirmName = ''
  try {
    const result = await ElMessageBox.prompt(
      `重置会清空容器系统盘，仅保留 /workspace 数据与现有端口映射。请输入小组名称「${view.value.group_name}」确认。`,
      '重置实验环境',
      { type: 'warning', confirmButtonText: '确认重置', cancelButtonText: '取消' },
    )
    confirmName = result.value
  } catch {
    return
  }
  working.value = true
  try {
    view.value = await resetEnv(confirmName)
    ElMessage.success('环境已重置')
    schedulePoll()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
    await load()
  } finally {
    working.value = false
  }
}

async function copy(value?: string, label = '内容') {
  if (!value) return
  if (await copyText(value)) ElMessage.success(`已复制${label}`)
  else ElMessage.error('复制失败，请手动选择')
}

onMounted(load)
onUnmounted(() => window.clearTimeout(pollTimer))
</script>

<template>
  <div>
    <div class="page-header">
      <div>
        <h1 class="page-title">我的环境</h1>
        <p class="page-subtitle">开通、启停与重置本组实验容器，配置 SSH 之外的端口映射</p>
      </div>
      <el-button :icon="RefreshLeft" :loading="loading" @click="load">刷新</el-button>
    </div>

    <div v-loading="loading">
      <section v-if="state === 'UNPROVISIONED'" class="surface-card empty-card">
        <h3>实验环境尚未开通</h3>
        <p v-if="view?.group_id">
          当前小组为第 {{ view.group_no }} 组「{{ view.group_name }}」。开通后平台会分配独立容器与固定 SSH/ClickHouse 入口。
        </p>
        <p v-else>你尚未加入小组，请先前往「我的小组」建组或入组。</p>
        <el-button
          v-if="view?.group_id"
          type="primary"
          size="large"
          :loading="working"
          @click="provision"
        >
          一键开通本组实验环境
        </el-button>
        <p v-if="view?.group_id" class="freeze-hint">
          开通后本组成员名单将冻结，不能再加入或退出；请先确认组员已就位，需调整成员请联系助教。
        </p>
      </section>

      <template v-else-if="view">
        <el-alert
          v-if="managed && view.last_error"
          class="sync-warning"
          type="error"
          :closable="false"
          show-icon
          :title="`环境操作失败：${view.last_error}`"
        />
        <el-alert
          v-if="view.gateway_sync_warning"
          class="sync-warning"
          type="error"
          :closable="false"
          show-icon
          title="宿主机网关配置尚未确认生效，请联系管理员在「宿主机管理」中手动对账。"
        />

        <section class="surface-card env-card">
          <div class="env-head">
            <div>
              <div class="env-title">
                第 {{ view.group_no }} 组 · {{ view.group_name }}
                <el-tag v-if="managed" :type="statusInfo.type" effect="light">{{ statusInfo.label }}</el-tag>
                <el-tag v-else type="info" effect="light">静态模式</el-tag>
              </div>
              <p class="env-sub">
                {{
                  managed
                    ? '托管容器由平台管理，重置仅清空系统盘并保留 /workspace。'
                    : '宿主机已切换为静态模式，启停、重置与端口修改暂时不可用。'
                }}
              </p>
            </div>
            <div v-if="managed" class="env-actions">
              <el-button
                v-if="failedProvision"
                type="primary"
                :icon="RefreshLeft"
                :loading="working"
                @click="provision"
              >
                重试开通
              </el-button>
              <el-button
                v-if="failedReset"
                type="warning"
                :icon="RefreshLeft"
                :loading="working"
                @click="reset"
              >
                重试重置
              </el-button>
              <el-button
                v-if="view.status === 'STOPPED'"
                type="success"
                :icon="VideoPlay"
                :loading="working"
                @click="togglePower('start')"
              >
                启动
              </el-button>
              <el-button
                v-else-if="!failedProvision && !failedReset"
                :icon="VideoPause"
                :disabled="view.status !== 'RUNNING'"
                :loading="working"
                @click="togglePower('stop')"
              >
                停止
              </el-button>
              <el-button
                v-if="!failedReset && !failedProvision"
                type="danger"
                plain
                :icon="WarningFilled"
                :disabled="busyState || !['RUNNING', 'STOPPED'].includes(view.status ?? '')"
                :loading="working"
                @click="reset"
              >
                重置环境
              </el-button>
            </div>
          </div>

          <el-descriptions :column="2" border class="env-desc">
            <el-descriptions-item label="SSH 命令">
              <div class="copy-row">
                <code>{{ view.ssh_command || '-' }}</code>
                <el-button link :icon="CopyDocument" @click="copy(view.ssh_command, 'SSH 命令')" />
              </div>
            </el-descriptions-item>
            <el-descriptions-item label="SSH 用户">
              <div class="copy-row">
                <code>{{ view.ssh_user || '-' }}</code>
                <el-button link :icon="CopyDocument" @click="copy(view.ssh_user, '用户名')" />
              </div>
            </el-descriptions-item>
            <el-descriptions-item label="初始密码">
              <div class="copy-row">
                <code>{{ showPassword ? view.ssh_password || '-' : view.ssh_password ? '••••••••' : '-' }}</code>
                <el-button link :icon="showPassword ? Hide : View" @click="showPassword = !showPassword" />
                <el-button link :icon="CopyDocument" @click="copy(view.ssh_password, '密码')" />
              </div>
            </el-descriptions-item>
            <el-descriptions-item v-if="managed" label="端口段">
              {{ view.locked_ports?.[0]?.host_port }}–{{
                view.locked_ports?.[2]?.host_port
              }}（含 SSH / ClickHouse HTTP / TCP 固定入口）
            </el-descriptions-item>
            <el-descriptions-item v-if="staticMode && !view.ssh_command" label="静态入口">
              <span class="muted">静态连接信息尚未配置，请联系管理员</span>
            </el-descriptions-item>
            <el-descriptions-item v-if="staticMode" label="端口段提示">
              {{ view.port_range_hint || '-' }}
            </el-descriptions-item>
            <el-descriptions-item v-if="view.static_note" label="说明" :span="2">
              {{ view.static_note }}
            </el-descriptions-item>
          </el-descriptions>

          <el-alert
            v-if="staticMode"
            class="static-tip"
            type="info"
            :closable="false"
            show-icon
            title="静态模式下连接信息只读；恢复托管后原容器、密码与端口映射将原样保留。"
          />
        </section>

        <section v-if="canPingClickHouse" class="surface-card ping-card">
          <div class="ping-head">
            <div>
              <h3 class="ping-title">ClickHouse 连通性预检</h3>
              <p class="ping-sub">
                使用容器内 ClickHouse 的只读凭据做一次零写入探活，确认端口、账号与库名可用后再提交作业
              </p>
            </div>
          </div>
          <ChPingButton />
        </section>

        <section
          v-if="managed && ['RUNNING', 'STOPPED'].includes(view.status ?? '')"
          class="surface-card mapping-card"
        >
          <PortMappingTable :view="view" @saved="(updated) => (view = updated)" />
        </section>
      </template>
    </div>
  </div>
</template>

<style scoped>
.page-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 18px;
}
.ping-card {
  margin-top: 18px;
  padding: 20px 22px;
}

.ping-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 14px;
}

.ping-title {
  margin: 0 0 4px;
  font-size: 15px;
  font-weight: 650;
  color: var(--ink-primary);
}

.ping-sub {
  margin: 0;
  font-size: 12.5px;
  color: var(--ink-muted);
}

.empty-card {
  padding: 44px 32px;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 14px;
  text-align: center;
}
.empty-card h3 {
  margin: 0;
}
.empty-card p {
  margin: 0;
  color: var(--ink-muted);
  max-width: 640px;
  line-height: 1.7;
}
.empty-card p.freeze-hint {
  margin-top: 4px;
  padding: 8px 12px;
  border-radius: var(--radius-sm, 6px);
  background: #fff7e6;
  border: 1px solid #f5d8a8;
  color: #92400e;
  font-size: 13px;
  font-weight: 600;
}
.env-card {
  padding: 22px 24px;
}
.mapping-card {
  margin-top: 18px;
  padding: 22px 24px;
}
.env-head {
  display: flex;
  justify-content: space-between;
  gap: 20px;
  flex-wrap: wrap;
  margin-bottom: 18px;
}
.env-title {
  display: flex;
  align-items: center;
  gap: 10px;
  font-size: 18px;
  font-weight: 600;
}
.env-sub {
  margin: 6px 0 0;
  color: var(--ink-muted);
  font-size: 13px;
}
.env-actions {
  display: flex;
  gap: 10px;
  align-items: center;
}
.env-desc {
  margin-top: 4px;
}
.copy-row {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}
.copy-row code {
  font-family: var(--font-mono, monospace);
  word-break: break-all;
}
.sync-warning {
  margin-bottom: 16px;
}
.static-tip {
  margin-top: 18px;
}
</style>
