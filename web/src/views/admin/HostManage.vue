<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Connection, Edit, Plus, Refresh, RefreshLeft, Tickets } from '@element-plus/icons-vue'
import {
  createHost,
  listHostEnvironments,
  listHosts,
  pingHost,
  reconcileHost,
  setStaticEnv,
  updateHost,
} from '@/api/env'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import type { AdminHostEnv, HostPayload, HostView, PortMapping, StaticEnvPayload } from '@/api/types'

const hosts = ref<HostView[]>([])
const loading = ref(false)
const saving = ref(false)

const dialogVisible = ref(false)
const editingID = ref<number | null>(null)
const form = reactive({
  name: '',
  ip: '',
  public_ip: '',
  docker_port: 2376,
  tls_cert_dir: '',
  gateway_container: 'lab-stream-gateway',
  gateway_conf_dir: '/etc/nginx/gateway',
  base_image: 'lab-base:ubuntu2204-v1',
  managed: true,
  max_groups: 13,
  allowed_group_range: '',
  cpu_limit_cores: 4,
  memory_limit_mb: 4096,
  enabled: true,
})

const envDrawer = ref(false)
const envHost = ref<HostView | null>(null)
const envs = ref<AdminHostEnv[]>([])
const envLoading = ref(false)

const staticVisible = ref(false)
const staticForm = reactive({
  group_id: undefined as number | undefined,
  host_id: undefined as number | undefined,
  base_port: 20020,
  ssh_host: '',
  ssh_port: undefined as number | undefined,
  ssh_user: 'root',
  ssh_password: '',
  ch_http_host: '',
  ch_http_port: 28123,
  ch_tcp_port: 29000,
  port_range_hint: '',
  note: '',
})

async function load() {
  loading.value = true
  try {
    hosts.value = await listHosts()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

function resetForm() {
  Object.assign(form, {
    name: '',
    ip: '',
    public_ip: '',
    docker_port: 2376,
    tls_cert_dir: '',
    gateway_container: 'lab-stream-gateway',
    gateway_conf_dir: '/etc/nginx/gateway',
    base_image: 'lab-base:ubuntu2204-v1',
    managed: true,
    max_groups: 13,
    allowed_group_range: '',
    cpu_limit_cores: 4,
    memory_limit_mb: 4096,
    enabled: true,
  })
}

function openCreate() {
  editingID.value = null
  resetForm()
  dialogVisible.value = true
}

function openEdit(host: HostView) {
  editingID.value = host.id
  Object.assign(form, {
    name: host.name,
    ip: host.ip,
    public_ip: host.public_ip,
    docker_port: host.docker_port,
    tls_cert_dir: host.tls_cert_dir,
    gateway_container: host.gateway_container,
    gateway_conf_dir: host.gateway_conf_dir,
    base_image: host.base_image,
    managed: host.managed,
    max_groups: host.max_groups,
    allowed_group_range: host.allowed_group_range ?? '',
    cpu_limit_cores: host.cpu_limit_cores,
    memory_limit_mb: host.memory_limit_mb,
    enabled: host.enabled,
  })
  dialogVisible.value = true
}

function payloadFromForm(): HostPayload {
  return {
    ...form,
    allowed_group_range: form.allowed_group_range.trim() || null,
  }
}

async function saveForm() {
  if (!form.name.trim() || !form.ip.trim()) {
    ElMessage.error('名称与 IP 必填')
    return
  }
  saving.value = true
  try {
    if (editingID.value) await updateHost(editingID.value, payloadFromForm())
    else await createHost(payloadFromForm())
    ElMessage.success(editingID.value ? '宿主机已更新' : '宿主机已创建')
    dialogVisible.value = false
    await load()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    saving.value = false
  }
}

function hostPayload(host: HostView): HostPayload {
  return {
    name: host.name,
    ip: host.ip,
    public_ip: host.public_ip,
    docker_port: host.docker_port,
    tls_cert_dir: host.tls_cert_dir,
    gateway_container: host.gateway_container,
    gateway_conf_dir: host.gateway_conf_dir,
    base_image: host.base_image,
    managed: host.managed,
    max_groups: host.max_groups,
    allowed_group_range: host.allowed_group_range,
    cpu_limit_cores: host.cpu_limit_cores,
    memory_limit_mb: host.memory_limit_mb,
    enabled: host.enabled,
  }
}

async function toggleHost(host: HostView) {
  try {
    await updateHost(host.id, hostPayload(host))
    ElMessage.success('宿主机配置已更新')
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    await load()
  }
}

async function ping(host: HostView) {
  try {
    const result = await pingHost(host.id)
    const lines = [
      `Docker: ${result.docker_ok ? '连通' : '不可达'}`,
      `网关: ${result.gateway_ok ? `连通（${result.gateway_version}）` : '不可达'}`,
    ]
    if (result.error) lines.push(`错误：${result.error}`)
    await ElMessageBox.alert(lines.join('\n'), `${host.name} 连通测试`, {
      confirmButtonText: '知道了',
    })
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  }
}

async function reconcile(host: HostView) {
  try {
    await reconcileHost(host.id)
    ElMessage.success('网关对账已执行')
    await load()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  }
}

async function openEnvs(host: HostView) {
  envHost.value = host
  envDrawer.value = true
  envLoading.value = true
  try {
    envs.value = await listHostEnvironments(host.id)
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    envLoading.value = false
  }
}

function openStatic(host: HostView) {
  Object.assign(staticForm, {
    group_id: undefined,
    host_id: host.id,
    base_port: 20020,
    ssh_host: host.public_ip,
    ssh_port: undefined,
    ssh_user: 'root',
    ssh_password: '',
    ch_http_host: host.public_ip,
    ch_http_port: 28123,
    ch_tcp_port: 29000,
    port_range_hint: '',
    note: '',
  })
  staticVisible.value = true
}

function formatPorts(mappings: PortMapping[]) {
  return mappings.map((m) => `${m.host_port}→${m.container_port}`).join(', ')
}

async function saveStatic() {
  if (!staticForm.group_id) {
    ElMessage.error('请输入小组 ID')
    return
  }
  if (!staticForm.host_id) {
    ElMessage.error('请选择宿主机')
    return
  }
  const payload: StaticEnvPayload = {
    host_id: staticForm.host_id,
    base_port: staticForm.base_port,
    ssh_host: staticForm.ssh_host || undefined,
    ssh_port: staticForm.ssh_port || undefined,
    ssh_user: staticForm.ssh_user,
    ssh_password: staticForm.ssh_password,
    ch_http_host: staticForm.ch_http_host,
    ch_http_port: staticForm.ch_http_port,
    ch_tcp_port: staticForm.ch_tcp_port,
    port_range_hint: staticForm.port_range_hint,
    note: staticForm.note,
  }
  saving.value = true
  try {
    await setStaticEnv(staticForm.group_id, payload)
    ElMessage.success('静态连接信息已保存')
    staticVisible.value = false
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <div>
    <div class="page-header">
      <div>
        <h1 class="page-title">宿主机管理</h1>
        <p class="page-subtitle">维护托管宿主机、连通性、网关版本与静态覆盖入口</p>
      </div>
      <div class="header-actions">
        <el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
        <el-button type="primary" :icon="Plus" @click="openCreate">新增宿主机</el-button>
      </div>
    </div>

    <section class="surface-card table-card" v-loading="loading">
      <el-table :data="hosts" size="small">
        <el-table-column label="宿主机" min-width="190">
          <template #default="{ row }">
            <div class="host-name">
              <span class="online-dot" :class="{ off: !row.online }" />
              <strong>{{ row.name }}</strong>
            </div>
            <div class="mono muted">{{ row.ip }}:{{ row.docker_port }}</div>
            <div class="mono muted">公网 {{ row.public_ip || '-' }}</div>
          </template>
        </el-table-column>
        <el-table-column label="托管 / 启用" width="150">
          <template #default="{ row }">
            <div class="switches">
              <el-switch v-model="row.managed" active-text="托管" @change="toggleHost(row)" />
              <el-switch v-model="row.enabled" active-text="启用" @change="toggleHost(row)" />
            </div>
          </template>
        </el-table-column>
        <el-table-column label="容量" width="85">
          <template #default="{ row }">
            <span :class="{ 'text-danger': row.occupied >= row.max_groups }">
              {{ row.occupied }} / {{ row.max_groups }}
            </span>
          </template>
        </el-table-column>
        <el-table-column label="网关版本" width="185">
          <template #default="{ row }">
            <el-tag
              size="small"
              :type="row.desired_config_version === row.applied_config_version ? 'success' : 'warning'"
            >
              desired {{ row.desired_config_version }} / applied {{ row.applied_config_version }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column label="镜像 / 端口段" min-width="180">
          <template #default="{ row }">
            <div class="mono muted">{{ row.base_image }}</div>
            <div class="muted">组号范围 {{ row.allowed_group_range || '不限' }}</div>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="320" fixed="right">
          <template #default="{ row }">
            <div class="row-actions">
              <el-button link type="primary" :icon="Connection" @click="ping(row)">探活</el-button>
              <el-button link :icon="RefreshLeft" @click="reconcile(row)">对账</el-button>
              <el-button link :icon="Tickets" @click="openEnvs(row)">容器</el-button>
              <el-button link :icon="Edit" @click="openEdit(row)">编辑</el-button>
              <el-button link @click="openStatic(row)">静态覆盖</el-button>
            </div>
          </template>
        </el-table-column>
      </el-table>
      <el-empty v-if="!loading && hosts.length === 0" description="尚未配置宿主机" />
    </section>

    <el-dialog v-model="dialogVisible" :title="editingID ? '编辑宿主机' : '新增宿主机'" width="640px">
      <el-form label-width="130px" label-position="right">
        <el-form-item label="名称" required><el-input v-model="form.name" maxlength="64" /></el-form-item>
        <el-form-item label="内网 IP" required><el-input v-model="form.ip" placeholder="192.168.0.211" /></el-form-item>
        <el-form-item label="公网 IP" required><el-input v-model="form.public_ip" placeholder="10.60.254.43" /></el-form-item>
        <el-form-item label="Docker 端口"><el-input-number v-model="form.docker_port" :min="1" :max="65535" /></el-form-item>
        <el-form-item label="证书目录" :required="form.managed">
          <el-input v-model="form.tls_cert_dir" placeholder="/data/docker-certs/host-a" />
          <div class="form-hint">必须位于后端只读挂载的 /data/docker-certs 下</div>
        </el-form-item>
        <el-form-item label="基础镜像" required><el-input v-model="form.base_image" /></el-form-item>
        <el-form-item label="网关容器"><el-input v-model="form.gateway_container" /></el-form-item>
        <el-form-item label="网关配置目录"><el-input v-model="form.gateway_conf_dir" /></el-form-item>
        <el-form-item label="最大组数"><el-input-number v-model="form.max_groups" :min="1" :max="250" /></el-form-item>
        <el-form-item label="组号范围">
          <el-input v-model="form.allowed_group_range" placeholder="1-10,20-30；留空表示不限" />
        </el-form-item>
        <el-form-item label="CPU 核数"><el-input-number v-model="form.cpu_limit_cores" :min="1" :max="128" /></el-form-item>
        <el-form-item label="内存 MiB"><el-input-number v-model="form.memory_limit_mb" :min="512" :step="512" /></el-form-item>
        <el-form-item label="托管 / 启用">
          <el-switch v-model="form.managed" active-text="托管" />
          <el-switch v-model="form.enabled" active-text="启用" class="inline-switch" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="saveForm">保存</el-button>
      </template>
    </el-dialog>

    <el-drawer v-model="envDrawer" :title="`${envHost?.name ?? ''} · 容器总览`" size="70%">
      <el-table v-loading="envLoading" :data="envs" size="small">
        <el-table-column prop="group_no" label="组号" width="70" />
        <el-table-column prop="group_name" label="小组" min-width="120" />
        <el-table-column prop="container_ip" label="容器 IP" width="140" />
        <el-table-column prop="base_port" label="端口段" width="100" />
        <el-table-column prop="status" label="状态" width="120" />
        <el-table-column label="自定义端口" min-width="180">
          <template #default="{ row }">
            <span v-if="row.port_mappings?.length" class="mono">
              {{ formatPorts(row.port_mappings) }}
            </span>
            <span v-else class="muted">-</span>
          </template>
        </el-table-column>
        <el-table-column prop="last_error" label="最近错误" min-width="200" show-overflow-tooltip />
      </el-table>
      <el-empty v-if="!envLoading && envs.length === 0" description="该宿主机尚无环境" />
    </el-drawer>

    <el-dialog v-model="staticVisible" title="静态环境覆盖" width="620px">
      <el-alert
        type="info"
        :closable="false"
        show-icon
        title="仅写入 static_override，不修改已有托管容器、密码与端口映射。"
        class="static-alert"
      />
      <el-form label-width="130px">
        <el-form-item label="小组 ID" required><el-input-number v-model="staticForm.group_id" :min="1" /></el-form-item>
        <el-form-item label="宿主机">
          <el-select v-model="staticForm.host_id" style="width: 100%">
            <el-option v-for="h in hosts" :key="h.id" :label="`${h.name} (${h.ip})`" :value="h.id" />
          </el-select>
        </el-form-item>
        <el-form-item label="base_port"><el-input-number v-model="staticForm.base_port" :min="1024" :max="65000" /></el-form-item>
        <el-form-item label="SSH Host">
          <el-input v-model="staticForm.ssh_host" placeholder="留空自动使用宿主机 public_ip" />
        </el-form-item>
        <el-form-item label="SSH Port">
          <el-input-number v-model="staticForm.ssh_port" :min="1" :max="65535" placeholder="留空使用 base_port" />
        </el-form-item>
        <el-form-item label="SSH 用户"><el-input v-model="staticForm.ssh_user" /></el-form-item>
        <el-form-item label="SSH 密码"><el-input v-model="staticForm.ssh_password" type="password" show-password /></el-form-item>
        <el-form-item label="CH HTTP Host"><el-input v-model="staticForm.ch_http_host" /></el-form-item>
        <el-form-item label="CH HTTP Port"><el-input-number v-model="staticForm.ch_http_port" :min="1" :max="65535" /></el-form-item>
        <el-form-item label="CH TCP Port"><el-input-number v-model="staticForm.ch_tcp_port" :min="1" :max="65535" /></el-form-item>
        <el-form-item label="端口段提示"><el-input v-model="staticForm.port_range_hint" /></el-form-item>
        <el-form-item label="说明"><el-input v-model="staticForm.note" type="textarea" :rows="3" /></el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="staticVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="saveStatic">保存</el-button>
      </template>
    </el-dialog>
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
.header-actions {
  display: flex;
  gap: 10px;
}
.table-card {
  padding: 12px 16px;
}
.host-name {
  display: flex;
  align-items: center;
  gap: 8px;
}
.online-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--success, #22c55e);
  display: inline-block;
}
.online-dot.off {
  background: var(--ink-muted);
}
.mono {
  font-family: var(--font-mono, monospace);
}
.muted {
  color: var(--ink-muted);
  font-size: 12px;
}
.switches {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.row-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 10px;
}
.row-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}
.text-danger {
  color: var(--danger, #dc2626);
  font-weight: 600;
}
.inline-switch {
  margin-left: 16px;
}
.form-hint {
  color: var(--ink-muted);
  font-size: 12px;
  line-height: 1.5;
}
.static-alert {
  margin-bottom: 14px;
}
</style>
