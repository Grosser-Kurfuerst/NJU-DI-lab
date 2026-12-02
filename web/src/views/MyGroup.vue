<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { createGroup, joinGroup, leaveGroup } from '@/api/group'
import { errorMessage } from '@/api/http'
import { copyText } from '@/utils/clipboard'
import { useAuthStore } from '@/stores/auth'
import { useGroupStore } from '@/stores/group'

const auth = useAuthStore()
const groupStore = useGroupStore()
const router = useRouter()
const createName = ref('')
const joinNo = ref<number | undefined>(undefined)
const working = ref(false)

async function refresh() {
  try {
    await groupStore.refresh()
    await auth.fetchMe()
  } catch (error) {
    ElMessage.error(errorMessage(error))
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
    ElMessage.error(errorMessage(error))
  } finally {
    working.value = false
  }
}

async function handleJoinById(id: number) {
  working.value = true
  try {
    await joinGroup({ group_id: id })
    ElMessage.success('加入成功')
    await refresh()
  } catch (error) {
    ElMessage.error(errorMessage(error))
  } finally {
    working.value = false
  }
}

async function handleJoinByNo() {
  if (!joinNo.value) {
    ElMessage.error('请输入组号')
    return
  }
  working.value = true
  try {
    await joinGroup({ group_no: joinNo.value })
    joinNo.value = undefined
    ElMessage.success('加入成功')
    await refresh()
  } catch (error) {
    ElMessage.error(errorMessage(error))
  } finally {
    working.value = false
  }
}

async function handleLeave() {
  working.value = true
  try {
    await leaveGroup()
    ElMessage.success('已退出小组')
    await refresh()
  } catch (error) {
    ElMessage.error(errorMessage(error))
  } finally {
    working.value = false
  }
}

async function copyKafka() {
  if (groupStore.mine && (await copyText(groupStore.mine.kafka_group_id))) {
    ElMessage.success('已复制 Kafka 消费组')
  }
}

onMounted(async () => {
  if (!auth.isStaff) await refresh()
})
</script>

<template>
  <div>
    <h2>我的小组</h2>
    <el-alert
      v-if="auth.isStaff"
      title="助教/管理员请前往「小组管理」页面进行编组与调人"
      type="info"
      :closable="false"
    >
      <el-button type="primary" class="staff-link" @click="router.push('/admin/groups')">前往小组管理</el-button>
    </el-alert>

    <template v-else>
      <el-card v-if="groupStore.mine" shadow="never" class="block">
        <template #header>
          <div class="card-head">
            <span>{{ groupStore.mine.name }}（第 {{ groupStore.mine.group_no }} 组）</span>
            <el-tag :type="groupStore.mine.locked ? 'warning' : 'success'">
              {{ groupStore.mine.locked ? '已锁定' : '未锁定' }}
            </el-tag>
          </div>
        </template>
        <el-descriptions :column="2" border>
          <el-descriptions-item label="人数">
            {{ groupStore.mine.members.length }} / {{ groupStore.mine.max_members }}
          </el-descriptions-item>
          <el-descriptions-item label="Kafka 消费组">
            <code>{{ groupStore.mine.kafka_group_id }}</code>
            <el-button text type="primary" size="small" @click="copyKafka">复制</el-button>
          </el-descriptions-item>
        </el-descriptions>
        <el-table :data="groupStore.mine.members" class="members">
          <el-table-column prop="student_id" label="学号" width="140" />
          <el-table-column prop="real_name" label="姓名" width="140" />
          <el-table-column prop="username" label="昵称" />
          <el-table-column label="组长" width="80">
            <template #default="{ row }">{{ row.is_leader ? '是' : '' }}</template>
          </el-table-column>
          <el-table-column prop="joined_at" label="加入时间" width="180">
            <template #default="{ row }">{{ new Date(row.joined_at).toLocaleString() }}</template>
          </el-table-column>
        </el-table>
        <el-button type="danger" plain :disabled="groupStore.mine.locked" :loading="working" @click="handleLeave">
          退出小组
        </el-button>
      </el-card>

      <template v-else>
        <el-card shadow="never" class="block">
          <template #header>创建小组</template>
          <div class="inline">
            <el-input v-model="createName" placeholder="小组名称" maxlength="64" class="name-input" />
            <el-button type="primary" :loading="working" @click="handleCreate">建组</el-button>
          </div>
        </el-card>

        <el-card shadow="never" class="block">
          <template #header>加入小组</template>
          <div class="inline">
            <el-input-number v-model="joinNo" :min="1" placeholder="按组号加入" />
            <el-button :loading="working" @click="handleJoinByNo">按组号加入</el-button>
          </div>
          <el-table :data="groupStore.openGroups" class="groups" empty-text="暂无开放小组">
            <el-table-column prop="group_no" label="组号" width="80" />
            <el-table-column prop="name" label="小组名称" />
            <el-table-column prop="leader_name" label="组长" width="120" />
            <el-table-column label="人数" width="100">
              <template #default="{ row }">{{ row.member_count }} / {{ row.max_members }}</template>
            </el-table-column>
            <el-table-column label="操作" width="100">
              <template #default="{ row }">
                <el-button size="small" type="primary" @click="handleJoinById(row.id)">加入</el-button>
              </template>
            </el-table-column>
          </el-table>
        </el-card>
      </template>
    </template>
  </div>
</template>

<style scoped>
.block {
  margin-bottom: 16px;
}
.card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.members {
  margin: 12px 0;
}
.inline {
  display: flex;
  align-items: center;
  gap: 12px;
}
.name-input {
  max-width: 320px;
}
.groups {
  margin-top: 16px;
}
.staff-link {
  margin-top: 12px;
}
</style>
