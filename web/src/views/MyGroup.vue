<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Check, CopyDocument, Lock, Plus, Search, Unlock, UserFilled } from '@element-plus/icons-vue'
import { createGroup, joinGroup, leaveGroup } from '@/api/group'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { copyText } from '@/utils/clipboard'
import { useAuthStore } from '@/stores/auth'
import { useGroupStore } from '@/stores/group'

const auth = useAuthStore()
const groupStore = useGroupStore()
const router = useRouter()
const createName = ref('')
const joinNo = ref<number | undefined>(undefined)
const searchKeyword = ref('')
const working = ref(false)
const copied = ref(false)

const filteredOpenGroups = computed(() => {
  const kw = searchKeyword.value.trim().toLowerCase()
  if (!kw) return groupStore.openGroups
  return groupStore.openGroups.filter(
    (g) =>
      g.name.toLowerCase().includes(kw) ||
      String(g.group_no).includes(kw) ||
      (g.leader_name || '').toLowerCase().includes(kw),
  )
})

async function refresh() {
  try {
    await groupStore.refresh()
    await auth.fetchMe()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  }
}

async function handleCreate() {
  if (!createName.value.trim()) {
    ElMessage.error('请输入小组名称')
    return
  }
  working.value = true
  try {
    await createGroup(createName.value.trim())
    createName.value = ''
    ElMessage.success('建组成功')
    await refresh()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    working.value = false
  }
}

async function handleJoinById(id: number) {
  working.value = true
  try {
    await joinGroup({ group_id: id })
    ElMessage.success('已加入该小组')
    await refresh()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    working.value = false
  }
}

async function handleJoinByNo() {
  if (!joinNo.value) {
    ElMessage.error('请输入要加入的组号')
    return
  }
  working.value = true
  try {
    await joinGroup({ group_no: joinNo.value })
    joinNo.value = undefined
    ElMessage.success('已加入该小组')
    await refresh()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    working.value = false
  }
}

async function handleLeave() {
  try {
    await ElMessageBox.confirm(
      '退出后若小组无其他成员将自动解散；若你是组长，组长将顺位交接给最早加入的队友。确认退出？',
      '退出小组',
      { type: 'warning', confirmButtonText: '确认退出', cancelButtonText: '取消' },
    )
  } catch {
    return
  }
  working.value = true
  try {
    await leaveGroup()
    ElMessage.success('已退出小组')
    await refresh()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    working.value = false
  }
}

async function copyKafka() {
  if (!groupStore.mine) return
  if (await copyText(groupStore.mine.kafka_group_id)) {
    copied.value = true
    ElMessage.success('已复制 Kafka 消费组')
    window.setTimeout(() => (copied.value = false), 1800)
  } else {
    ElMessage.error('复制失败，请手动选择')
  }
}

onMounted(async () => {
  if (!auth.isStaff) await refresh()
})
</script>

<template>
  <div>
    <div class="page-header">
      <div>
        <h1 class="page-title">我的小组</h1>
        <p class="page-subtitle">组建或加入实验小组，查看队友信息与本组 Kafka 消费组标识</p>
      </div>
    </div>

    <section v-if="auth.isStaff" class="staff-card surface-card">
      <div class="staff-icon"><el-icon><UserFilled /></el-icon></div>
      <div class="staff-body">
        <h3>助教 / 管理员无需自助加入学生小组</h3>
        <p>你可以直接前往「小组管理」查看全班分组、强制建组、跨组调人、锁定小组或批量导入 Kafka 水印。</p>
        <el-button type="primary" @click="router.push('/admin/groups')">前往小组管理</el-button>
      </div>
    </section>

    <template v-else>
      <template v-if="groupStore.mine">
        <section class="group-hero surface-card">
          <div class="group-hero-left">
            <div class="group-no-badge mono tabular">#{{ String(groupStore.mine.group_no).padStart(2, '0') }}</div>
            <div>
              <div class="group-name-row">
                <h2 class="group-name">{{ groupStore.mine.name }}</h2>
                <span class="lock-pill" :class="groupStore.mine.locked ? 'locked' : 'open'">
                  <el-icon><component :is="groupStore.mine.locked ? Lock : Unlock" /></el-icon>
                  <span>{{ groupStore.mine.locked ? '已锁定' : '未锁定' }}</span>
                </span>
              </div>
              <div class="group-meta tabular">
                第 {{ groupStore.mine.group_no }} 组 · 当前人数 {{ groupStore.mine.members.length }} /
                {{ groupStore.mine.max_members }}
              </div>
            </div>
          </div>

          <div class="group-hero-right">
            <div class="kafka-pill">
              <span class="kafka-k">Kafka 消费组</span>
              <code class="kafka-v">{{ groupStore.mine.kafka_group_id }}</code>
              <el-button size="small" :type="copied ? 'success' : 'primary'" plain @click="copyKafka">
                <el-icon><component :is="copied ? Check : CopyDocument" /></el-icon>
                <span>{{ copied ? '已复制' : '复制' }}</span>
              </el-button>
            </div>
          </div>
        </section>

        <section class="members-card surface-card">
          <div class="section-head">
            <h3>小组成员</h3>
            <el-button
              type="danger"
              plain
              size="small"
              :disabled="groupStore.mine.locked"
              :loading="working"
              @click="handleLeave"
            >
              {{ groupStore.mine.locked ? '小组已锁定，不可退出' : '退出小组' }}
            </el-button>
          </div>
          <el-table :data="groupStore.mine.members">
            <el-table-column label="成员" min-width="200">
              <template #default="{ row }">
                <div class="member-cell">
                  <span class="member-avatar">{{ (row.real_name || 'U').slice(0, 1) }}</span>
                  <div>
                    <div class="member-name">
                      {{ row.real_name }}
                      <el-tag v-if="row.is_leader" size="small" effect="light" class="leader-tag">组长</el-tag>
                    </div>
                    <div class="member-sub mono">{{ row.student_id }}</div>
                  </div>
                </div>
              </template>
            </el-table-column>
            <el-table-column prop="username" label="昵称" width="160" />
            <el-table-column label="加入时间" width="200">
              <template #default="{ row }">
                <span class="tabular">{{ new Date(row.joined_at).toLocaleString('zh-CN', { hour12: false }) }}</span>
              </template>
            </el-table-column>
          </el-table>
        </section>
      </template>

      <div v-else class="lobby-grid">
        <div class="lobby-side">
          <section class="action-card surface-card">
            <h3>创建新小组</h3>
            <p class="card-desc">成为小组组长，系统将自动分配最小可用正整数正式组号。</p>
            <el-input
              v-model="createName"
              placeholder="输入小组名称（如 DataSpark）"
              maxlength="64"
              @keyup.enter="handleCreate"
            />
            <el-button type="primary" :loading="working" class="full-btn" @click="handleCreate">
              <el-icon><Plus /></el-icon>
              <span>立即建组</span>
            </el-button>
          </section>

          <section class="action-card surface-card">
            <h3>按组号快捷加入</h3>
            <p class="card-desc">已有队友建好小组？直接输入对方告知的组号加入。</p>
            <div class="join-row">
              <el-input-number v-model="joinNo" :min="1" placeholder="输入组号" class="join-input" />
              <el-button type="primary" plain :loading="working" @click="handleJoinByNo">加入</el-button>
            </div>
          </section>
        </div>

        <section class="lobby-main surface-card">
          <div class="section-head">
            <div>
              <h3>开放小组大厅</h3>
              <p class="card-desc">仅展示未锁定且未满员的小组</p>
            </div>
            <el-input
              v-model="searchKeyword"
              placeholder="搜索组号、组名或组长"
              clearable
              class="search-input"
              :prefix-icon="Search"
            />
          </div>

          <el-table :data="filteredOpenGroups" empty-text="当前暂无可加入的开放小组">
            <el-table-column label="组号" width="84">
              <template #default="{ row }">
                <span class="mono tabular">#{{ String(row.group_no).padStart(2, '0') }}</span>
              </template>
            </el-table-column>
            <el-table-column prop="name" label="小组名称" min-width="150" />
            <el-table-column prop="leader_name" label="组长" width="110">
              <template #default="{ row }">{{ row.leader_name || '空组（首人任组长）' }}</template>
            </el-table-column>
            <el-table-column label="人数" width="96">
              <template #default="{ row }">
                <span class="tabular">{{ row.member_count }} / {{ row.max_members }}</span>
              </template>
            </el-table-column>
            <el-table-column label="操作" width="92" align="right">
              <template #default="{ row }">
                <el-button size="small" type="primary" :loading="working" @click="handleJoinById(row.id)">
                  加入
                </el-button>
              </template>
            </el-table-column>
          </el-table>
        </section>
      </div>
    </template>
  </div>
</template>

<style scoped>
.staff-card {
  display: flex;
  align-items: flex-start;
  gap: 18px;
  padding: 28px;
}

.staff-icon {
  width: 48px;
  height: 48px;
  border-radius: 12px;
  background: var(--nju-purple-soft);
  color: var(--nju-purple);
  font-size: 22px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.staff-body h3 {
  margin: 0 0 6px;
  font-size: 17px;
}

.staff-body p {
  margin: 0 0 16px;
  color: var(--ink-muted);
}

.group-hero {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 20px;
  flex-wrap: wrap;
  padding: 22px 24px;
  margin-bottom: 18px;
}

.group-hero-left {
  display: flex;
  align-items: center;
  gap: 16px;
}

.group-no-badge {
  width: 56px;
  height: 56px;
  border-radius: 14px;
  background: linear-gradient(135deg, var(--nju-purple), #82349e);
  color: #ffffff;
  font-size: 20px;
  font-weight: 700;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.group-name-row {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.group-name {
  margin: 0;
  font-size: 20px;
  font-weight: 700;
}

.lock-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 12px;
  font-weight: 600;
  padding: 2px 9px;
  border-radius: 999px;
}

.lock-pill.open {
  background: #ecfdf5;
  color: #047857;
}

.lock-pill.locked {
  background: #fef3c7;
  color: #b45309;
}

.group-meta {
  margin-top: 4px;
  font-size: 13px;
  color: var(--ink-muted);
}

.kafka-pill {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 10px 14px;
  border-radius: 10px;
  background: var(--nju-purple-soft);
  border: 1px solid var(--nju-purple-border);
}

.kafka-k {
  font-size: 12px;
  font-weight: 600;
  color: var(--nju-purple);
}

.kafka-v {
  font-size: 13.5px;
  font-weight: 650;
  color: var(--ink-primary);
}

.members-card {
  padding: 20px 22px;
}

.section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  margin-bottom: 14px;
}

.section-head h3 {
  margin: 0;
  font-size: 16px;
  font-weight: 700;
}

.member-cell {
  display: flex;
  align-items: center;
  gap: 10px;
}

.member-avatar {
  width: 32px;
  height: 32px;
  border-radius: 999px;
  background: var(--nju-purple-soft);
  color: var(--nju-purple);
  font-weight: 700;
  font-size: 13px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
}

.member-name {
  font-weight: 600;
  color: var(--ink-primary);
  display: flex;
  align-items: center;
  gap: 6px;
}

.member-sub {
  font-size: 12px;
  color: var(--ink-muted);
}

.lobby-grid {
  display: grid;
  grid-template-columns: 340px 1fr;
  gap: 18px;
  align-items: start;
}

.lobby-side {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.action-card,
.lobby-main {
  padding: 20px 22px;
}

.action-card h3 {
  margin: 0 0 6px;
  font-size: 16px;
  font-weight: 700;
}

.card-desc {
  margin: 0 0 14px;
  font-size: 13px;
  color: var(--ink-muted);
}

.section-head .card-desc {
  margin: 2px 0 0;
}

.full-btn {
  width: 100%;
  margin-top: 12px;
}

.join-row {
  display: flex;
  gap: 10px;
}

.join-input {
  flex: 1;
}

.search-input {
  width: 230px;
}

@media (max-width: 900px) {
  .lobby-grid {
    grid-template-columns: 1fr;
  }
}
</style>
