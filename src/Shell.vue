<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref } from 'vue'
import {
  MonitorCog,
  Server,
  ArrowRight,
  ArrowLeft,
  RefreshCw,
  Copy,
  Check,
  Link2,
  Unlink,
  Power,
  Settings2,
  X,
  Plus,
  LoaderCircle,
  Download,
  ExternalLink,
  CheckCircle2,
  Sparkles,
  Sun,
  Moon,
  Terminal,
} from '@lucide/vue'
import App from './App.vue'
import RemoteDesktop from './RemoteDesktop.vue'
import InputCheck from './InputCheck.vue'
import BrandMark from './BrandMark.vue'
import { latency, post, routes, type Device, type StreamOptions, type UpdateInfo } from './api'
import { theme, toggleTheme } from './theme'

type Role = 'manager' | 'device' | 'external' | ''
type MacTools = {
  autostart: boolean
  autostartState?: 'disabled' | 'enabled' | 'stale' | 'conflict'
  autostartTarget?: string
  cliInstalled: boolean
  cliState?: 'missing' | 'installed' | 'stale' | 'incomplete' | 'conflict'
  cliTarget?: string
  cliInPath: boolean
  cliPath: string
  skillInstalled: boolean
  skillState?: 'missing' | 'installed' | 'incomplete' | 'outdated' | 'custom'
  skillPath: string
  appPath: string
}
type Setup = {
  role: Role
  name: string
  control: string
  ssh: boolean
  desktop: boolean
  desktopPeer?: string
  desktopControl?: boolean
  desktopPermit?: string
  desktopTarget?: string
  desktopMode?: Device['desktop']
  desktopError?: string
  desktopHealth?: Device['desktopHealth']
  stage: string
  login: string
  ip: string
  message: string
  defaultName: string
  version?: string
  confirmStartup?: boolean
  repo?: string
  managed: boolean
  managerAuthorized: boolean
  paired: Device[]
  managerQuality?: Device['quality']
  sshService?: 'responding' | 'unreachable' | 'unknown'
  code?: string
  mac?: MacTools
}
const data = ref<Setup>()
const pending = ref(false)
const error = ref('')
const role = ref<Role>('')
const name = ref('')
const control = ref('')
const allowSSH = ref(false)
const allowDesktop = ref(false)
const desktopControl = ref(false)
const selectedManager = ref('')
const targetManager = computed(() => {
  const state = data.value
  if (!state?.desktopControl) return
  const id = state.desktopMode ? state.desktopTarget : selectedManager.value
  const manager = id ? state.paired.find(d => d.id === id) : state.paired[0]
  if (!manager) return
  return {
    ...manager,
    desktop: state.desktopMode,
    desktopHealth: state.desktopHealth,
    desktopError: state.desktopTarget === manager.id ? state.desktopError : undefined,
    quality: manager.id === state.paired[0]?.id ? state.managerQuality : undefined,
  }
})
function connectManager(action: string, stream?: StreamOptions) {
  const id = targetManager.value?.id
  if (!id) return
  selectedManager.value = id
  update(action, { id, stream })
}
const editing = ref(false)
const consoleSession = ref(0)
const code = ref('')
const invite = ref('')
const copied = ref('')
const sshResult = ref('')
const sshLabels = {
  responding: '本机 SSH 已响应',
  unreachable: '无法连接本机端口',
  unknown: '未收到 SSH 标识',
}
const stale = ref(false)
const managerOnline = computed(() => !stale.value && data.value?.paired[0]?.online)
const linkSample = computed(() => (managerOnline.value ? data.value?.managerQuality : undefined))
const linkLabel = computed(() => {
  if (stale.value) return '状态未知'
  if (!managerOnline.value) return '等待管理端上线'
  const q = linkSample.value
  if (!q) return '正在探测'
  return q.rttMs == null ? routes[q.route] : routes[q.route] + ' · ' + latency(q.rttMs)
})
const controlLabel = computed(() => {
  const c = data.value?.control
  if (!c) return 'Tailscale'
  return 'Headscale · ' + c.replace(/^https?:\/\//, '')
})
const pairModal = ref<HTMLDialogElement>()
const confirm = ref<HTMLDialogElement>()
const updateModal = ref<HTMLDialogElement>()
const macModal = ref<HTMLDialogElement>()
const macError = ref('')
const macNotice = ref('')
const macBusy = ref('')
const removal = ref<Device>()
const updateInfo = ref<UpdateInfo>()
const checkingUpdate = ref(false)
const applyingUpdate = ref(false)
const updateError = ref('')
const updateLabel = computed(() =>
  updateInfo.value?.applied
    ? '等待重启'
    : updateInfo.value?.available
      ? '发现更新'
      : data.value?.version || '检查更新',
)
const status = computed(() => data.value?.stage === 'Running')
const hasConsole = computed(
  () =>
    data.value?.role === 'external' ||
    (data.value?.role === 'manager' &&
      status.value &&
      (!data.value.managed || data.value.managerAuthorized)),
)
const roles = {
  manager: '管理端',
  device: '设备端',
  external: '外部组网',
  '': '选择模式',
}
let revision = 0
let confirmedStartup = false
let polling = false
async function update(action = 'status', args: object = {}) {
  const passive = action === 'status'
  if (pending.value || (passive && polling)) return
  if (!passive) {
    pending.value = true
    error.value = ''
  } else polling = true
  const rev = ++revision
  try {
    const next = await post<Setup>('/setup', { action, ...args })
    if (rev !== revision) return
    if (action === 'choose') {
      editing.value = false
      consoleSession.value++
      role.value = ''
      code.value = ''
      invite.value = ''
    }
    if (action === 'pair') code.value = ''
    if (action === 'issue') {
      invite.value = next.code || ''
      copied.value = ''
      pairModal.value?.showModal()
    }
    if (action === 'forget') {
      confirm.value?.close()
      removal.value = undefined
    }
    if (invite.value && !next.code) {
      invite.value = ''
      pairModal.value?.close()
    }
    if (action === 'choose' || !next.ssh || next.paired[0]?.id !== data.value?.paired[0]?.id)
      sshResult.value = ''
    if (next.sshService)
      sshResult.value =
        sshLabels[next.sshService] + ' · ' + new Date().toLocaleTimeString('zh-CN', { hour12: false })
    stale.value = false
    data.value = next
    if (next.confirmStartup && !confirmedStartup) {
      await nextTick()
      await post('/setup', { action: 'ready' })
      confirmedStartup = true
    }
    if (error.value.startsWith('无法连接')) error.value = ''
  } catch (e) {
    if (passive && rev === revision) stale.value = true
    if (rev === revision)
      error.value =
        e instanceof TypeError ? '无法连接本机服务，请重新打开 AI Net。' : (e as Error).message
  } finally {
    if (passive) polling = false
    else pending.value = false
  }
}
function select(next: Role) {
  role.value = next
  name.value = data.value?.name || data.value?.defaultName || 'ainet'
  control.value = data.value?.control || ''
  allowDesktop.value = next === data.value?.role && !!data.value?.desktop
  desktopControl.value = next === 'device' && !!data.value?.desktopControl
  selectedManager.value = ''
  allowSSH.value = next === 'device' && !!data.value?.ssh
  error.value = ''
}
function choose() {
  update('choose', {
    role: role.value,
    name: name.value.trim().toLowerCase(),
    control: control.value.trim().replace(/\/+$/, ''),
    ssh: allowSSH.value,
    desktop: allowDesktop.value,
    desktopControl: desktopControl.value,
  })
}
function settings() {
  editing.value = true
  select('')
}
function back() {
  editing.value = false
  select('')
}
function forget(d: Device) {
  removal.value = d
  confirm.value?.showModal()
}
async function copy(text: string, key = 'default') {
  try {
    await navigator.clipboard.writeText(text)
    copied.value = key
    setTimeout(() => {
      if (copied.value === key) copied.value = ''
    }, 1800)
  } catch {
    error.value = '请选中文本并手动复制。'
  }
}
function cancelInvite() {
  if (invite.value) {
    invite.value = ''
    update('cancel')
  }
}
async function checkForUpdate(silent = false) {
  if (checkingUpdate.value || applyingUpdate.value || updateInfo.value?.applied) return
  checkingUpdate.value = true
  if (!silent) updateError.value = ''
  try {
    updateInfo.value = await post<UpdateInfo>('/setup', { action: 'check-update' })
  } catch (e) {
    if (!silent) {
      updateError.value =
        e instanceof TypeError ? '无法连接本机服务，请稍后重试。' : (e as Error).message
    }
  } finally {
    checkingUpdate.value = false
  }
}
function openUpdateSheet() {
  updateError.value = ''
  updateModal.value?.showModal()
  if (!updateInfo.value && !checkingUpdate.value) {
    checkForUpdate(false)
  }
}
async function installUpdate() {
  const selection = updateInfo.value?.selection
  if (!selection || applyingUpdate.value || checkingUpdate.value || updateInfo.value?.applied) return
  applyingUpdate.value = true
  updateError.value = ''
  try {
    updateInfo.value = await post<UpdateInfo>('/setup', { action: 'apply-update', selection })
  } catch (e) {
    updateError.value =
      e instanceof TypeError ? '下载中断，请检查网络或手动前往 GitHub 更新。' : (e as Error).message
  } finally {
    applyingUpdate.value = false
  }
}
async function openReleasePage() {
  try {
    await post('/setup', { action: 'open-release', url: updateInfo.value?.releaseUrl || '' })
  } catch (e) {
    updateError.value = (e as Error).message
  }
}
function openMacSheet() {
  macError.value = ''
  macNotice.value = ''
  macModal.value?.showModal()
}
async function runMacAction(action: string, okMessage: string) {
  if (macBusy.value) return
  macBusy.value = action
  macError.value = ''
  macNotice.value = ''
  try {
    data.value = await post<Setup>('/setup', { action })
    macNotice.value = okMessage
  } catch (e) {
    macError.value = (e as Error).message
  } finally {
    macBusy.value = ''
  }
}
let timer: number
onMounted(() => {
  update()
  checkForUpdate(true)
  timer = window.setInterval(() => {
    if (!document.hidden && (data.value?.role === 'manager' || data.value?.role === 'device')) update()
  }, 2400)
})
onUnmounted(() => clearInterval(timer))
</script>

<template>
  <div v-if="error || data?.message" class="alert top-alert" role="alert">
    {{ error || data?.message }}<button v-if="error" @click="error = ''"><X /></button>
  </div>
  <div v-if="hasConsole" v-show="!editing">
    <App
      :key="consoleSession"
      :hidden="editing"
      :embedded="data?.role === 'manager'"
      :managed="!!data?.managed"
      :paired="data?.paired.map((d) => d.id).join(',') || ''"
      @forget="forget"
    >
      <button
        class="icon-toggle"
        :aria-label="theme === 'dark' ? '切换浅色外观' : '切换深色外观'"
        :title="theme === 'dark' ? '切换浅色外观' : '切换深色外观'"
        @click="toggleTheme"
      >
        <Sun v-if="theme === 'dark'" /><Moon v-else />
      </button>
      <button v-if="data?.mac" class="mac-tools-trigger" @click="openMacSheet">
        <Terminal />Mac 集成
      </button>
      <button class="update-trigger" :class="{ hasNew: updateInfo?.available }" @click="openUpdateSheet">
        <Download />{{ updateLabel }}<i v-if="updateInfo?.available" />
      </button>
      <button class="mode-settings" @click="settings"><Settings2 />切换模式</button>
      <button v-if="data?.desktopPermit" class="mode-settings" :disabled="pending" @click="update('disconnect-desktop')">
        {{ data.desktopPeer ? '断开桌面 · ' + data.desktopPeer : '撤回本机桌面授权' }}
      </button>
      <template #receive="{ device }">
        <div v-if="data?.desktop" class="prop-row">
          <span>本机桌面</span>
          <InputCheck v-if="data.desktopPeer && data.desktopPermit === device.id" />
          <button v-if="data.desktopPermit === device.id" class="link" :disabled="pending" @click="update('disconnect-desktop')">
            {{ data.desktopPeer ? '断开并撤回授权' : '已允许这台设备 · 撤回' }}
          </button>
          <button v-else class="link" :disabled="pending || !device.online || !!data.desktopPermit" @click="update('permit-desktop', { id: device.id })">
            {{ data.desktopPermit ? '已授权其他设备' : '允许这台设备连接本机（重启失效）' }}
          </button>
        </div>
      </template>
      <template #pair v-if="data?.role === 'manager' && !data.managed"
        ><button class="primary add" :disabled="pending" @click="update('issue')">
          <Plus />配对设备
        </button></template
      >
    </App>
  </div>
  <div v-if="!hasConsole || editing" class="welcome">
    <header class="welcome-header">
      <div class="wrap bar">
        <div class="brand"><BrandMark class="brand-logo" />AI Net</div>
        <div class="tools">
          <button
            class="icon-toggle"
            :aria-label="theme === 'dark' ? '切换浅色外观' : '切换深色外观'"
            :title="theme === 'dark' ? '切换浅色外观' : '切换深色外观'"
            @click="toggleTheme"
          >
            <Sun v-if="theme === 'dark'" /><Moon v-else />
          </button>
          <button v-if="data?.mac" class="mac-tools-trigger" @click="openMacSheet">
            <Terminal />Mac 集成
          </button>
          <button
            class="update-trigger"
            :class="{ hasNew: updateInfo?.available }"
            @click="openUpdateSheet"
          >
            <Download />{{ updateLabel }}<i v-if="updateInfo?.available" />
          </button>
          <button v-if="editing" @click="back"><ArrowLeft />返回{{ roles[data!.role] }}</button>
          <button v-else-if="data?.role" @click="settings"><Settings2 />切换模式</button>
          <button v-else @click="post('/setup', { action: 'quit' }).catch(() => {})">
            <Power />退出
          </button>
        </div>
      </div>
    </header>
    <main v-if="!data" class="empty">
      <LoaderCircle v-if="!error" class="spin" /><button v-else class="link" @click="update()">
        重试
      </button>
    </main>
    <main v-else-if="!data.role || editing" class="chooser">
      <template v-if="!role">
        <BrandMark class="hero-brand" />
        <h1>这台电脑用来做什么？</h1>
        <p>
          {{
            editing
              ? '切换后会结束当前会话，原有身份会保留。'
              : '选择这台设备的角色，以后可以随时切换。'
          }}
        </p>
        <div class="choices">
          <button class="panel choice" @click="select('manager')">
            <span class="hero-icon"><MonitorCog /></span>
            <h2>管理端</h2>
            <p>管理设备、远程桌面与 SSH 终端。</p>
            <span class="cta">管理其他设备<ArrowRight /></span>
          </button>
          <button class="panel choice secondary" @click="select('device')">
            <span class="hero-icon"><Server /></span>
            <h2>设备端</h2>
            <p>让管理端连接这台电脑或开发板。</p>
            <span class="cta">接入管理端<ArrowRight /></span>
          </button>
        </div>
      </template>
      <form v-else class="panel enrollment" @submit.prevent="choose">
        <button class="link" type="button" @click="select('')"><ArrowLeft />重新选择</button>
        <h2>设置{{ roles[role] }}</h2>
        <p>两端需登录同一个网络。AI Net 已内置 Tailscale，连接后将记住此模式。</p>
        <label
          >本机名称<input v-model.trim="name" required maxlength="63" placeholder="例如 mac-mini"
        /></label>
        <label v-if="role === 'device'" class="checkline"
          ><input v-model="allowSSH" type="checkbox" />允许已授权的管理端连接本机 SSH 服务</label
        >
        <label class="checkline">
          <input v-model="allowDesktop" type="checkbox" />
          {{ role === 'manager' ? '允许指定设备控制本机桌面（需在设备详情中授权）' : '允许已授权的管理端通过 Sunshine 查看桌面和控制键鼠' }}
        </label>
        <label v-if="role === 'device'" class="checkline">
          <input v-model="desktopControl" type="checkbox" />
          允许从本机连接管理端桌面（需安装 Moonlight）
        </label>
        <details :open="!!control">
          <summary>使用自建 Headscale</summary>
          <label
            >协调服务器地址<input v-model.trim="control" type="url" placeholder="留空使用 Tailscale"
          /></label>
        </details>
        <p v-if="control && role === 'device'">
          Headscale 授权的管理端可读取系统信息、运行时间和磁盘用量。
        </p>
        <button class="primary" :disabled="pending || !name">
          {{ pending ? '正在连接…' : '连接网络' }}<ArrowRight />
        </button>
      </form>
    </main>
    <main v-else class="chooser">
      <section v-if="status && data.role === 'device' && (data.managed || data.paired.length)" class="panel node-dashboard">
        <div class="node-head">
          <div class="node-id">
            <span class="hero-icon"><Server /></span>
            <div>
              <div class="node-name-row">
                <h2>{{ data.name }}</h2>
                <span class="pill" :class="stale ? 'muted-pill' : 'live-pill'">{{
                  stale ? '状态未知' : '运行中'
                }}</span>
              </div>
              <small>{{ roles[data.role] }}</small>
            </div>
          </div>
          <button
            v-if="data.ip"
            class="ip-pill"
            type="button"
            @click="copy(data.ip, 'ip')"
            title="点击复制虚拟 IP"
          >
            <code>{{ data.ip }}</code>
            <span>{{ copied === 'ip' ? '已复制' : '复制' }}</span>
          </button>
        </div>

        <div v-if="data.paired.length" class="topo-card" :class="{ active: linkSample?.rttMs != null }">
          <div class="topo-node">
            <span class="topo-glyph local"><Server /></span>
            <div>
              <strong>本机</strong>
              <code>{{ data.ip }}</code>
            </div>
          </div>
          <div class="topo-link">
            <span
              class="topo-badge"
              :title="
                linkSample
                  ? '最近探测 ' + new Date(linkSample.measuredAt).toLocaleTimeString('zh-CN')
                  : undefined
              "
              >{{ linkLabel }}</span
            >
            <svg class="topo-svg" viewBox="0 0 160 14" preserveAspectRatio="none" aria-hidden="true">
              <line x1="4" y1="7" x2="156" y2="7" :class="{ flowing: linkSample?.rttMs != null }" />
            </svg>
          </div>
          <div class="topo-node right">
            <div>
              <strong :title="data.paired[0].name">{{ data.paired[0].name }}</strong>
              <span class="peer-state" :class="{ online: managerOnline }">
                <span class="dot-wrap"><i class="dot-pulse" /><i class="dot-core" /></span>
                {{ stale ? '状态未知' : managerOnline ? '管理端在线' : '管理端离线' }}
              </span>
            </div>
            <span class="topo-glyph peer"><MonitorCog /></span>
          </div>
        </div>

        <div class="prop-list">
          <div class="prop-row">
            <span>协调网络</span>
            <code class="prop-val">{{ controlLabel }}</code>
          </div>
          <div v-if="data.managed" class="prop-row">
            <span>授权管理端</span>
            <span class="prop-val">{{
              data.paired.map((d) => d.name + (stale ? '' : d.online ? '（在线）' : '（离线）')).join('、') ||
              '暂无可见的管理端'
            }}</span>
          </div>
          <div class="prop-row">
            <span>远程桌面</span>
            <span v-if="!data.desktop" class="pill muted-pill">未允许</span>
            <div v-else class="ssh-test">
              <span class="prop-val">{{ data.desktopPeer ? '通道已打开 · ' + data.desktopPeer : '已允许 · 需启动 Sunshine' }}</span>
              <InputCheck v-if="data.desktopPeer" />
              <button v-if="data.desktopPeer" class="link" :disabled="pending" @click="update('disconnect-desktop')">断开连接</button>
            </div>
          </div>
          <div class="prop-row">
            <span>SSH 交互终端</span>
            <span v-if="!data.ssh" class="pill muted-pill">未允许</span>
            <div v-else class="ssh-test">
              <span class="prop-val">{{ sshResult || '已允许 · 服务未检测' }}</span>
              <button
                class="link"
                type="button"
                :disabled="pending || stale"
                @click="update('check-ssh')"
              >
                检测本机 SSH
              </button>
            </div>
          </div>
          <div class="prop-row">
            <span>授权只读检查</span>
            <span class="prop-val">系统信息 · 运行时间 · 磁盘用量</span>
          </div>
          <div class="prop-row">
            <span>后台保活</span>
            <span class="prop-dim">保持 AI Net 进程运行以接受连接</span>
          </div>
        </div>

        <div v-if="data.desktopControl && data.paired.length">
          <label class="prop-row">连接管理端桌面
            <select :value="targetManager?.id || ''" :disabled="pending || !!data.desktopMode"
              @change="selectedManager = ($event.target as HTMLSelectElement).value">
              <option disabled value="">请选择管理端</option>
              <option v-for="d in data.paired" :key="d.id" :value="d.id">{{ d.name }} · {{ d.ip }}</option>
            </select>
          </label>
          <RemoteDesktop v-if="targetManager" :key="targetManager.id" :device="targetManager" reverse
            :disabled="pending || stale || !targetManager.online || !!data.desktopPeer" @control="connectManager" />
        </div>
        <div class="node-foot">
          <span v-if="data.managed" class="prop-dim">
            {{ stale ? '组网状态待刷新' : '已注册，无需配对。管理端需由 Headscale 分配 tag:ainet-manager。' }}
          </span>
          <span v-else class="prop-dim">端到端加密，仅响应已配对管理端</span>
          <button v-if="!data.managed" class="danger-ghost" @click="forget(data.paired[0])"><Unlink />解除配对</button>
        </div>
      </section>

      <section v-else class="panel enrollment">
        <div class="node-title">
          <span class="hero-icon"><Server v-if="data.role === 'device'" /><MonitorCog v-else /></span>
          <div>
            <h2>{{ data.name }}</h2>
            <small>{{ roles[data.role] }} · {{ data.ip || '等待分配地址' }}</small>
          </div>
        </div>
        <template v-if="!status">
          <h3>
            {{
              data.login
                ? '完成组网认证'
                : data.stage === 'NeedsMachineAuth'
                  ? '等待网络管理员批准'
                  : '正在连接网络…'
            }}
          </h3>
          <p>
            两端使用相同的{{ data.control ? ' Headscale ' : ' Tailscale ' }}网络，连接成功后会自动继续。
          </p>
          <template v-if="data.login">
            <button class="primary" @click="update('login')">在浏览器中登录<ArrowRight /></button>
            <button class="login-copy" @click="copy(data.login, 'login')">
              {{ copied === 'login' ? '已复制' : '复制登录链接' }}
            </button>
          </template>
          <button v-else class="outline" @click="update()"><RefreshCw />刷新状态</button>
        </template>
        <template v-else-if="data.managed">
          <h3>等待管理端授权</h3>
          <p>请在 Headscale 为本机分配 <code>tag:ainet-manager</code>。授权后将自动显示可见节点。</p>
          <button class="outline" @click="update()"><RefreshCw />刷新状态</button>
        </template>
        <template v-else>
          <h3><Link2 />配对管理端</h3>
          <p>
            在管理端点击“配对设备”，将一次性配对码粘贴到这里。配对后允许对方读取系统信息、运行时间和磁盘用量。
          </p>
          <form @submit.prevent="update('pair', { code })">
            <input
              aria-label="一次性配对码"
              v-model.trim="code"
              required
              placeholder="输入配对码"
              autocomplete="off"
            /><button class="primary" :disabled="pending || !code">确认配对</button>
          </form>
        </template>
      </section>
    </main>
  </div>
  <dialog ref="pairModal" @close="cancelInvite">
    <div class="title">
      <h2>配对设备</h2>
      <button aria-label="关闭" @click="pairModal?.close()"><X /></button>
    </div>
    <p>在另一台设备上选择“设备端”，登录同一个网络后粘贴下方配对码。配对码十分钟内有效，仅可使用一次。</p>
    <code class="paircode">{{ invite }}</code>
    <button class="primary" @click="copy(invite, 'invite')">
      <Copy />{{ copied === 'invite' ? '已复制' : '复制配对码' }}
    </button>
  </dialog>
  <dialog ref="confirm">
    <h2>解除与 {{ removal?.name }} 的配对？</h2>
    <p>本机会拒绝原有连接。如需再次连接，请在两端清除旧配对并重新生成配对码。</p>
    <div class="actions">
      <button class="outline" @click="confirm?.close()">取消</button
      ><button class="primary" @click="update('forget', { id: removal?.id })">解除配对</button>
    </div>
  </dialog>
  <dialog ref="updateModal" class="update-sheet" aria-label="软件更新">
    <div class="title">
      <span class="glyph"><Sparkles /></span>
      <div>
        <h2>软件更新</h2>
        <small
          >{{ data?.repo || 'GitHub Releases' }} · 当前
          {{ data?.version || updateInfo?.current || 'dev' }}</small
        >
      </div>
      <button aria-label="关闭" @click="updateModal?.close()"><X /></button>
    </div>
    <div v-if="updateError" class="alert">{{ updateError }}</div>
    <div v-if="checkingUpdate" class="update-status">
      <LoaderCircle class="spin" />正在从 GitHub 检查最新版本…
    </div>
    <template v-else-if="updateInfo">
      <div class="update-card" :class="{ ready: updateInfo.available || updateInfo.applied }">
        <div class="update-head">
          <CheckCircle2 v-if="!updateInfo.available || updateInfo.applied" class="ok-icon" />
          <Download v-else class="new-icon" />
          <div>
            <strong>{{
              updateInfo.applied
                ? '更新已就绪 · ' + updateInfo.latest
                : updateInfo.available
                  ? '可用更新 · ' + updateInfo.latest
                  : 'AI Net 已是最新版本'
            }}</strong>
            <small v-if="updateInfo.publishedAt">
              发布于 {{ new Date(updateInfo.publishedAt).toLocaleDateString('zh-CN') }}
              {{ updateInfo.asset ? ' · ' + updateInfo.asset : '' }}
            </small>
          </div>
        </div>
        <p class="update-msg">{{ updateInfo.message }}</p>
        <pre v-if="updateInfo.notes" class="release-notes">{{ updateInfo.notes }}</pre>
      </div>
    </template>
    <div class="actions update-actions">
      <button
        v-if="updateInfo?.applied"
        class="primary"
        @click="post('/setup', { action: 'quit' }).catch(() => {})"
      >
        <Power />退出 AI Net 以完成更新
      </button>
      <button
        v-else-if="updateInfo?.available && updateInfo?.canInstall"
        class="primary"
        :disabled="applyingUpdate"
        @click="installUpdate"
      >
        <LoaderCircle v-if="applyingUpdate" class="spin" /><Download v-else />{{
          applyingUpdate ? '正在下载并校验…' : '立即下载更新'
        }}
      </button>
      <button
        v-if="!updateInfo?.applied"
        class="outline"
        :disabled="checkingUpdate || applyingUpdate"
        @click="checkForUpdate(false)"
      >
        <RefreshCw :class="{ spin: checkingUpdate }" />重新检查
      </button>
      <button class="outline" @click="openReleasePage"><ExternalLink />GitHub</button>
    </div>
  </dialog>
  <dialog ref="macModal" class="mac-sheet" aria-label="Mac 系统集成">
    <div class="title">
      <span class="glyph"><Terminal /></span>
      <div>
        <h2>Mac 系统集成</h2>
        <small>{{ data?.mac?.appPath || 'AI Net.app' }}</small>
      </div>
      <button aria-label="关闭" @click="macModal?.close()"><X /></button>
    </div>
    <div v-if="macError" class="alert">{{ macError }}</div>
    <div v-if="macNotice" class="mac-ok">{{ macNotice }}</div>
    <div v-if="data?.mac" class="mac-items">
      <div class="mac-item">
        <div>
          <strong>登录后自动启动</strong>
          <small v-if="data.mac.autostartState === 'stale'">
            应用已移动，旧启动项仍指向 {{ data.mac.autostartTarget || '原路径' }}，可修复路径或移除旧项
          </small>
          <small v-else-if="data.mac.autostartState === 'conflict'">
            检测到非 AI Net 管理的启动项，已保留原文件未覆盖
          </small>
          <small v-else>通过 LaunchAgent 在登录桌面后自动常驻菜单栏</small>
        </div>
        <div class="mac-item-actions">
          <button
            v-if="data.mac.autostartState === 'stale'"
            class="outline"
            :disabled="!!macBusy"
            @click="runMacAction('mac-autostart-on', '已更新登录自启路径')"
          >
            修复路径
          </button>
          <button
            v-if="data.mac.autostartState === 'stale' || data.mac.autostart"
            class="outline"
            :disabled="!!macBusy"
            @click="runMacAction('mac-autostart-off', '已移除登录后自动启动')"
          >
            {{ data.mac.autostartState === 'stale' ? '移除旧项' : '已开启 · 关闭' }}
          </button>
          <button
            v-else
            class="outline"
            :disabled="!!macBusy || data.mac.autostartState === 'conflict'"
            @click="runMacAction('mac-autostart-on', '已开启登录后自动启动')"
          >
            {{ data.mac.autostartState === 'conflict' ? '存在冲突' : '开启自启' }}
          </button>
        </div>
      </div>
      <div class="mac-item">
        <div>
          <strong>全局 ainet 命令（zsh / bash）</strong>
          <small v-if="data.mac.cliState === 'stale'">
            旧命令链接指向 {{ data.mac.cliTarget || '已移动的应用' }}，可修复路径或移除
          </small>
          <small v-else-if="data.mac.cliState === 'incomplete'">
            命令链接存在，但 Shell PATH 配置不完整，请修复配置或移除
          </small>
          <small v-else-if="data.mac.cliState === 'conflict'">
            无法确认命令归属，已保留原文件。请检查 {{ data.mac.cliTarget || data.mac.cliPath }}
          </small>
          <small v-else>
            {{
              data.mac.cliInstalled
                ? data.mac.cliInPath
                  ? '已安装并生效 · ' + data.mac.cliPath
                  : '已安装 · 新终端自动生效（当前终端可执行 export PATH="$PATH:$HOME/.local/bin"）'
                : '安装至 ~/.local/bin/ainet 并自动配置 zsh / bash PATH'
            }}
          </small>
        </div>
        <div class="mac-item-actions">
          <button
            v-if="data.mac.cliState === 'stale' || data.mac.cliState === 'incomplete'"
            class="outline"
            :disabled="!!macBusy"
            @click="runMacAction('mac-install-cli', '已修复全局 ainet 命令配置')"
          >
            修复配置
          </button>
          <button
            v-if="data.mac.cliInstalled || data.mac.cliState === 'stale' || data.mac.cliState === 'incomplete'"
            class="outline"
            :disabled="!!macBusy"
            @click="runMacAction('mac-remove-cli', '已移除全局 ainet 命令')"
          >
            {{ data.mac.cliInstalled ? '已安装 · 移除' : '移除' }}
          </button>
          <button
            v-else
            class="outline"
            :disabled="!!macBusy || data.mac.cliState === 'conflict'"
            @click="runMacAction('mac-install-cli', '已安装全局 ainet 命令（新开终端自动生效）')"
          >
            {{ data.mac.cliState === 'conflict' ? '存在冲突' : '一键安装' }}
          </button>
        </div>
      </div>
      <div class="mac-item">
        <div>
          <strong>AI Agent Skill（ainet-gateway）</strong>
          <small v-if="data.mac.skillState === 'custom'">
            检测到自定义 Skill（{{ data.mac.skillPath }}），已保留原内容未覆盖
          </small>
          <small v-else-if="data.mac.skillState === 'outdated'">
            检测到旧版内置 Skill，可安全更新至最新版本
          </small>
          <small v-else-if="data.mac.skillState === 'incomplete'">
            Skill 内容已是最新，请修复校验记录以便后续更新
          </small>
          <small v-else>{{ data.mac.skillPath }}</small>
        </div>
        <div class="mac-item-actions">
          <button
            class="outline"
            :disabled="!!macBusy || data.mac.skillState === 'custom'"
            @click="runMacAction('mac-install-skill', '已校验最新 ainet-gateway Skill')"
          >
            <template v-if="data.mac.skillState === 'custom'">自定义已保留</template>
            <template v-else-if="data.mac.skillState === 'outdated'">更新 Skill</template>
            <template v-else-if="data.mac.skillState === 'incomplete'">修复校验</template>
            <template v-else>{{ data.mac.skillInstalled ? '已安装 · 校验' : '一键安装' }}</template>
          </button>
        </div>
      </div>
    </div>
  </dialog>
</template>
