<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ArrowDown, Collection, Cpu, DocumentChecked, Management, Monitor, Notebook, Setting, SwitchButton, Tickets, User, UserFilled } from '@element-plus/icons-vue'
import { useAuthStore } from '@/stores/auth'
import { useGroupStore } from '@/stores/group'
import UserProfileDrawer from '@/components/UserProfileDrawer.vue'

const auth = useAuthStore()
const groupStore = useGroupStore()
const router = useRouter()
const route = useRoute()
const drawerVisible = ref(false)

interface NavItem {
  path: string
  label: string
  icon: typeof Notebook
  section: 'student' | 'admin'
}

const navItems = computed<NavItem[]>(() => {
  const items: NavItem[] = [
    { path: '/experiments', label: '实验大厅', icon: Notebook, section: 'student' },
    { path: '/my-group', label: '我的小组', icon: UserFilled, section: 'student' },
  ]
  if (!auth.isStaff) {
    items.push({ path: '/my-env', label: '我的环境', icon: Monitor, section: 'student' })
    items.push({ path: '/submissions', label: '我的提交', icon: Tickets, section: 'student' })
  }
  if (auth.isStaff) {
    items.push({ path: '/admin/groups', label: '小组管理', icon: Collection, section: 'admin' })
  }
  if (auth.isAdmin) {
    items.push({ path: '/admin/hosts', label: '宿主机管理', icon: Cpu, section: 'admin' })
    items.push({ path: '/admin/users', label: '用户与名册', icon: Management, section: 'admin' })
    items.push({ path: '/admin/experiments', label: '实验管理', icon: Setting, section: 'admin' })
    items.push({ path: '/admin/test-units', label: '评测规则', icon: DocumentChecked, section: 'admin' })
  }
  return items
})

const studentNavs = computed(() => navItems.value.filter((i) => i.section === 'student'))
const adminNavs = computed(() => navItems.value.filter((i) => i.section === 'admin'))

const roleLabel = computed(() => {
  switch (auth.user?.role) {
    case 'ADMIN':
      return '管理员'
    case 'TA':
      return '助教'
    default:
      return '学生'
  }
})

const avatarText = computed(() => {
  const name = auth.user?.real_name || auth.user?.username || 'U'
  return name.slice(0, 1).toUpperCase()
})

function isActive(path: string) {
  if (path === '/experiments') {
    return route.path === '/experiments' || route.path.startsWith('/experiments/')
  }
  return route.path.startsWith(path)
}

async function handleLogout() {
  await auth.logout()
  groupStore.reset()
  router.push('/login')
}
</script>

<template>
  <div class="shell" :class="{ 'viewport-fit': route.meta.fullWidth }">
    <header class="topbar">
      <div class="topbar-inner">
        <div class="brand" @click="router.push('/experiments')">
          <div class="brand-mark" aria-hidden="true">
            <svg viewBox="0 0 24 24" width="18" height="18" fill="none">
              <path
                d="M5 18V6h3l6.5 8.2V6H18v12h-3L8.5 9.8V18H5z"
                fill="currentColor"
              />
            </svg>
          </div>
          <div class="brand-text">
            <span class="brand-name">NJU-DI Lab</span>
            <span class="brand-sub">数据集成实验平台</span>
          </div>
        </div>

        <nav class="nav" aria-label="主导航">
          <div class="nav-group">
            <router-link
              v-for="item in studentNavs"
              :key="item.path"
              :to="item.path"
              class="nav-link"
              :class="{ active: isActive(item.path) }"
            >
              <el-icon class="nav-icon"><component :is="item.icon" /></el-icon>
              <span>{{ item.label }}</span>
            </router-link>
          </div>

          <template v-if="adminNavs.length > 0">
            <span class="nav-divider" aria-hidden="true" />
            <div class="nav-group">
              <router-link
                v-for="item in adminNavs"
                :key="item.path"
                :to="item.path"
                class="nav-link"
                :class="{ active: isActive(item.path) }"
              >
                <el-icon class="nav-icon"><component :is="item.icon" /></el-icon>
                <span>{{ item.label }}</span>
              </router-link>
            </div>
          </template>
        </nav>

        <el-dropdown
          trigger="click"
          @command="(cmd: string) => (cmd === 'logout' ? handleLogout() : (drawerVisible = true))"
        >
          <button type="button" class="user-trigger">
            <span class="avatar">{{ avatarText }}</span>
            <span class="user-meta">
              <span class="user-name">{{ auth.user?.username || auth.user?.real_name || '账号' }}</span>
              <span class="user-role" :class="`role-${(auth.user?.role || 'STUDENT').toLowerCase()}`">
                {{ roleLabel }}
              </span>
            </span>
            <el-icon class="caret"><ArrowDown /></el-icon>
          </button>
          <template #dropdown>
            <el-dropdown-menu>
              <div class="dropdown-header">
                <div class="dropdown-name">{{ auth.user?.real_name }}</div>
                <div class="dropdown-id mono">{{ auth.user?.student_id }}</div>
              </div>
              <el-dropdown-item command="profile">
                <el-icon><User /></el-icon>
                <span>个人资料与安全</span>
              </el-dropdown-item>
              <el-dropdown-item command="logout" divided>
                <el-icon><SwitchButton /></el-icon>
                <span>退出登录</span>
              </el-dropdown-item>
            </el-dropdown-menu>
          </template>
        </el-dropdown>
      </div>
    </header>

    <main class="main">
      <div class="main-inner" :class="{ 'full-width': route.meta.fullWidth }">
        <router-view :key="route.fullPath" />
      </div>
    </main>

    <UserProfileDrawer v-model="drawerVisible" />
  </div>
</template>

<style scoped>
.shell {
  min-height: 100vh;
  display: flex;
  flex-direction: column;
  background: var(--surface-page);
}

/* 全宽页面（批阅页）锁定视口高度，由内部 Flex 分配剩余高度，避免外层再滚动。 */
.shell.viewport-fit {
  height: 100vh;
  overflow: hidden;
}

.topbar {
  position: sticky;
  top: 0;
  z-index: 40;
  height: 62px;
  background: rgba(255, 255, 255, 0.88);
  backdrop-filter: blur(12px);
  -webkit-backdrop-filter: blur(12px);
  border-bottom: 1px solid var(--line-subtle);
}

.topbar-inner {
  max-width: 1240px;
  height: 100%;
  margin: 0 auto;
  padding: 0 24px;
  display: flex;
  align-items: center;
  gap: 20px;
}

.brand {
  display: flex;
  align-items: center;
  gap: 10px;
  cursor: pointer;
  user-select: none;
  flex-shrink: 0;
}

.brand-mark {
  width: 34px;
  height: 34px;
  border-radius: 9px;
  background: linear-gradient(135deg, var(--nju-purple), #82349e);
  color: #fff;
  display: flex;
  align-items: center;
  justify-content: center;
  box-shadow: 0 2px 8px rgba(99, 38, 120, 0.25);
}

.brand-text {
  display: flex;
  flex-direction: column;
  line-height: 1.15;
}

.brand-name {
  font-weight: 700;
  font-size: 15px;
  letter-spacing: -0.02em;
  color: var(--ink-primary);
}

.brand-sub {
  font-size: 11px;
  color: var(--ink-muted);
}

.nav {
  flex: 1;
  display: flex;
  align-items: center;
  gap: 8px;
  overflow-x: auto;
  scrollbar-width: none;
}

.nav::-webkit-scrollbar {
  display: none;
}

.nav-group {
  display: flex;
  align-items: center;
  gap: 4px;
}

.nav-divider {
  width: 1px;
  height: 18px;
  background: var(--line-subtle);
  margin: 0 4px;
  flex-shrink: 0;
}

.nav-link {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 7px 12px;
  border-radius: 8px;
  font-size: 13.5px;
  font-weight: 500;
  color: var(--ink-secondary);
  text-decoration: none;
  white-space: nowrap;
  transition: background-color 0.16s ease, color 0.16s ease;
}

.nav-link:hover {
  background: var(--surface-muted);
  color: var(--ink-primary);
}

.nav-link.active {
  background: var(--nju-purple-soft);
  color: var(--nju-purple);
  font-weight: 600;
}

.nav-icon {
  font-size: 15px;
}

.user-trigger {
  display: inline-flex;
  align-items: center;
  gap: 9px;
  padding: 4px 10px 4px 5px;
  border: 1px solid var(--line-subtle);
  border-radius: 999px;
  background: var(--surface-card);
  cursor: pointer;
  transition: border-color 0.16s ease, box-shadow 0.16s ease;
  flex-shrink: 0;
}

.user-trigger:hover {
  border-color: var(--nju-purple-border);
  box-shadow: var(--shadow-xs);
}

.avatar {
  width: 28px;
  height: 28px;
  border-radius: 999px;
  background: var(--nju-purple-soft);
  color: var(--nju-purple);
  font-weight: 700;
  font-size: 13px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
}

.user-meta {
  display: flex;
  align-items: center;
  gap: 6px;
}

.user-name {
  font-size: 13px;
  font-weight: 600;
  color: var(--ink-primary);
  max-width: 110px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.user-role {
  font-size: 11px;
  font-weight: 600;
  padding: 1px 6px;
  border-radius: 999px;
}

.role-student {
  background: #eff6ff;
  color: #1d4ed8;
}

.role-ta {
  background: #fef3c7;
  color: #b45309;
}

.role-admin {
  background: var(--nju-purple-soft);
  color: var(--nju-purple);
}

.caret {
  font-size: 12px;
  color: var(--ink-faint);
}

.dropdown-header {
  padding: 8px 14px 10px;
  border-bottom: 1px solid var(--el-border-color-lighter);
  margin-bottom: 4px;
}

.dropdown-name {
  font-weight: 600;
  font-size: 13.5px;
  color: var(--ink-primary);
}

.dropdown-id {
  font-size: 12px;
  color: var(--ink-muted);
}

.main {
  flex: 1;
  min-height: 0;
}

.main-inner {
  max-width: 1240px;
  margin: 0 auto;
  padding: 26px 24px 48px;
}

/* 全宽批阅页放开宽度上限并占满剩余高度，保障 PDF 阅读体验。 */
.main-inner.full-width {
  max-width: none;
  height: 100%;
  min-height: 0;
  padding: 14px 20px 16px;
  display: flex;
  flex-direction: column;
}

@media (max-width: 768px) {
  .topbar-inner {
    padding: 0 14px;
    gap: 10px;
  }
  .brand-sub,
  .user-name {
    display: none;
  }
  .main-inner {
    padding: 18px 14px 36px;
  }
}
</style>
