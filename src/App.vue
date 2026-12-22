<script setup lang="ts">
import { defineAsyncComponent, computed, onMounted, onUnmounted, ref, watch } from 'vue'
import {
  Boxes,
  ListChecks,
  CircleHelp,
  RefreshCw,
  Search,
  ChevronDown,
  ChevronRight,
  Cpu,
  Monitor,
  Server,
  Terminal,
  Play,
  Copy,
  Hand,
  LockKeyhole,
  ShieldCheck,
  X,
  LoaderCircle,
  Activity,
  Check,
  HardDrive,
  Clock3,
  Radio,
  Unplug,
} from '@lucide/vue'
import BrandMark from './BrandMark.vue'
import {
  api,
  checks,
  routes,
  statuses,
  type Check as CheckType,
  type State,
  type Device,
  type Job,
} from './api'

const ShellTerminal = defineAsyncComponent(() => import('./Terminal.vue'))
const props = defineProps<{ embedded: boolean; paired: string }>()
defineEmits<{ forget: [device: Device] }>()
const terminalDevice = ref<Device>()
const session = ref(0)
watch(
  () => props.paired,
  () => sync('refresh'),
)
const state = ref<State>({ devices: [], jobs: [], demo: true, warning: '' })
const filter = ref('all')
const query = ref('')
const selected = ref('')
const historyPage = ref(false)
const help = ref<HTMLDialogElement>()
const check = ref<CheckType>('system')
const icons = { system: Cpu, uptime: Clock3, disk: HardDrive }
const username = ref('')
const error = ref('')
const ready = ref(false)
const refreshing = ref(false)
const changing = ref(false)
const copied = ref('')
const pending = ref(new Set<string>())
const online = computed(() => state.value.devices.filter((d) => d.online).length)
const directCount = computed(
  () => state.value.devices.filter((d) => d.online && d.quality?.route === 'direct').length,
)
const relayedCount = computed(
  () =>
    state.value.devices.filter(
      (d) => d.online && (d.quality?.route === 'derp' || d.quality?.route === 'peer-relay'),
    ).length,
)
const list = computed(() =>
  state.value.devices.filter(
    (d) =>
      (filter.value === 'all' || d.online === (filter.value === 'online')) &&
      [d.ip, d.name, d.os].join(' ').toLowerCase().includes(query.value.trim().toLowerCase()),
  ),
)
const device = computed(() => list.value.find((d) => d.id === selected.value) || list.value[0])
const latest = computed(() => state.value.jobs.find((j) => j.device === device.value?.id))
const busy = computed(
  () => device.value?.busy || (device.value ? pending.value.has(device.value.id) : false),
)
const login = computed(() =>
  device.value
    ? 'ssh -F none -o StrictHostKeyChecking=yes -l ' + device.value.user + ' ' + device.value.ip
    : '',
)
watch(
  () => device.value?.id,
  (id) => {
    if (id) selected.value = id
    terminalDevice.value = undefined
    username.value = ''
    copied.value = ''
    check.value = 'system'
  },
)
watch(device, (current) => {
  const opened = terminalDevice.value
  if (
    opened &&
    (!current?.manual ||
      !current.online ||
      !current.supported ||
      current.id !== opened.id ||
      current.ip !== opened.ip ||
      current.name !== opened.name ||
      current.user !== opened.user)
  ) {
    terminalDevice.value = undefined
  }
})
function closeTerminal() {
  terminalDevice.value = undefined
  sync()
}
function resetFilter() {
  query.value = ''
  filter.value = 'all'
}
function icon(d: Device) {
  if (/server/i.test(d.name)) return Server
  if (/rk3588|jetson|raspberry/i.test(d.name)) return Cpu
  return Monitor
}
function latency(ms?: number) {
  if (ms == null) return '—'
  return ms < 1 ? '<1 ms' : Math.round(ms) + ' ms'
}
function sampleTitle(d: Device) {
  const q = d.quality
  if (!q) return
  const time = new Date(q.measuredAt).toLocaleTimeString('zh-CN', { hour12: false })
  return [state.value.demo ? '模拟数据' : '最近探测', time, q.region?.toUpperCase()]
    .filter(Boolean)
    .join(' · ')
}
function notify(e: unknown) {
  error.value = e instanceof TypeError ? '连接中断，请检查本机网关。' : String((e as Error).message)
}
let revision = 0
let polling = false
let ticks = 0
async function sync(action = 'state') {
  if (action === 'state' && (refreshing.value || polling || changing.value)) return
  const current = ++revision
  if (action === 'refresh') {
    ticks = 0
    refreshing.value = true
    error.value = ''
  } else polling = true
  try {
    const data = await api<State>(action)
    if (revision === current) {
      state.value = data
      ready.value = true
      if (error.value.startsWith('连接中断')) error.value = ''
    }
  } catch (e) {
    notify(e)
  } finally {
    if (action === 'refresh') refreshing.value = false
    else polling = false
  }
}
async function control(action: string) {
  if (!device.value) return
  changing.value = true
  error.value = ''
  revision++
  try {
    state.value = await api<State>(action, device.value.id, props.embedded ? 'local' : username.value)
    username.value = ''
  } catch (e) {
    notify(e)
  } finally {
    changing.value = false
  }
}
async function run() {
  if (!device.value) return
  const id = device.value.id
  pending.value.add(id)
  error.value = ''
  try {
    await api<Job>('run', id, '', check.value)
  } catch (e) {
    notify(e)
  } finally {
    pending.value.delete(id)
    await sync()
  }
}
async function copy(key: string, content: string) {
  try {
    await navigator.clipboard.writeText(content)
    copied.value = key
    setTimeout(() => {
      copied.value = ''
    }, 1800)
  } catch {
    error.value = '复制失败，请手动选择内容。'
  }
}
let timer: number
function onVisibilityChange() {
  if (!document.hidden && !changing.value && !refreshing.value) sync('refresh')
}
onMounted(() => {
  document.addEventListener('visibilitychange', onVisibilityChange)
  sync('refresh')
  ticks = 0
  timer = window.setInterval(() => {
    if (!document.hidden && !changing.value && !refreshing.value)
      sync(++ticks % 30 ? 'state' : 'refresh')
  }, 1000)
})
onUnmounted(() => {
  clearInterval(timer)
  document.removeEventListener('visibilitychange', onVisibilityChange)
})
</script>

<template>
  <header>
    <div class="wrap bar">
      <div class="brand">
        <BrandMark class="brand-logo" />AI Net
      </div>
      <nav>
        <button :class="{ active: !historyPage }" @click="historyPage = false"><Boxes />设备管理</button>
        <button :class="{ active: historyPage }" @click="historyPage = true">
          <ListChecks />任务记录
        </button>
      </nav>
      <div class="tools">
        <span v-if="ready" class="environment" :class="{ live: !state.demo }"
          ><Radio />{{ state.demo ? '演示模式' : embedded ? '管理端' : '外部组网' }}</span
        >
        <slot /><button class="help-button" @click="help?.showModal()"><CircleHelp />接入说明</button>
      </div>
    </div>
  </header>
  <main class="wrap">
    <div class="heading">
      <div class="heading-copy">
        <h1>{{ historyPage ? '任务记录' : '设备管理' }}</h1>
        <span v-if="!historyPage && ready" class="summary">
          <b />{{ online }} / {{ state.devices.length }} 台在线
          <template v-if="directCount"><i />P2P 直连 {{ directCount }} 台</template>
          <template v-if="relayedCount"><i />中继 {{ relayedCount }} 台</template>
          <template v-if="state.jobs.length"><i />任务 {{ state.jobs.length }} 条</template>
        </span>
        <span v-else-if="historyPage" class="summary">本次会话 · {{ state.jobs.length }} 条</span>
      </div>
      <button class="outline" :disabled="refreshing || changing" @click="sync('refresh')">
        <RefreshCw :class="{ spin: refreshing }" />刷新
      </button>
      <slot name="pair" v-if="!historyPage" />
    </div>
    <div class="alert" role="alert" v-if="error || state.warning">
      {{ error || state.warning
      }}<button v-if="error" aria-label="关闭提示" @click="error = ''"><X /></button>
    </div>
    <section v-if="historyPage" class="panel log">
      <div v-if="!state.jobs.length" class="empty">
        <ListChecks />本次会话还没有任务记录<button class="link" @click="historyPage = false">
          前往设备管理
        </button>
      </div>
      <details v-for="j in state.jobs" :key="j.seq">
        <summary>
          <ChevronRight /><time>{{
            new Date(j.time).toLocaleTimeString('zh-CN', { hour12: false })
          }}</time>
          <strong>{{ j.name }}</strong><span>{{ checks[j.check] }}</span
          ><span>{{ j.actor }}</span>
          <span :class="j.status">{{ statuses[j.status] }}</span>
        </summary>
        <pre>$ {{ j.command }}{{ '\n' + j.output }}</pre>
      </details>
    </section>
    <div v-else class="layout">
      <section class="panel fleet">
        <div class="filters">
          <label class="search"
            ><Search /><input
              v-model="query"
              aria-label="搜索设备"
              type="search"
              placeholder="搜索设备名称、系统或 IP"
          /></label>
          <label class="filter"
            ><select v-model="filter" aria-label="筛选在线状态">
              <option value="all">全部状态</option>
              <option value="online">在线</option>
              <option value="offline">离线</option></select
            ><ChevronDown
          /></label>
        </div>
        <div class="row labels">
          <span>设备名称</span><span class="ip-label">虚拟 IP</span><span>状态</span>
          <span class="connection"><span>连接方式</span><span>延迟</span></span>
          <span>控制权限</span>
        </div>
        <div class="rows">
          <button
            v-for="d in list"
            :key="d.id"
            class="row item"
            :aria-pressed="device?.id === d.id"
            @click="selected = d.id"
          >
            <span class="identity"
              ><span class="glyph"><component :is="icon(d)" /></span
              ><span
                ><strong :title="d.name">{{ d.name }}</strong
                ><small>{{ d.os || '未知系统' }}</small></span
              ></span
            >
            <code :title="d.ip">{{ d.ip }}</code>
            <span class="online" :class="{ offline: !d.online }"
              ><b />{{ d.online ? '在线' : '离线' }}</span
            >
            <span class="connection" :title="sampleTitle(d)">
              <span :class="d.quality?.route">{{
                !d.online ? '—' : d.quality ? routes[d.quality.route] || d.quality.route : '测量中'
              }}</span>
              <span>{{ d.online ? latency(d.quality?.rttMs) : '' }}</span>
            </span>
            <span class="grant" :class="{ waiting: !d.user, manual: d.manual }">{{
              !d.supported ? '不支持' : d.manual ? '人工接管' : d.user ? '已授权' : '待授权'
            }}</span>
            <ChevronRight class="arrow" />
          </button>
          <div v-if="!list.length" class="empty">
            <Unplug />{{
              !ready ? '等待连接网关' : state.devices.length ? '没有匹配的设备' : '暂无可用设备'
            }}
            <button v-if="state.devices.length" class="link" @click="resetFilter">清除筛选</button>
            <button v-else class="link" @click="help?.showModal()">查看接入说明</button>
          </div>
        </div>
      </section>
      <aside class="panel detail" v-if="device">
        <div class="title">
          <span class="glyph"><component :is="icon(device)" /></span>
          <div>
            <h2>{{ device.name }}</h2>
            <code>{{ device.user && !embedded ? device.user + '@' : '' }}{{ device.ip }}</code>
          </div>
        </div>
        <div v-if="!device.supported || !device.online" class="empty">
          <Unplug />{{ device.online ? '暂不支持该系统的检查命令' : '设备离线，暂时无法执行任务' }}
        </div>
        <form v-else-if="!device.user" @submit.prevent="control('grant')">
          <h3><LockKeyhole />设备授权</h3>
          <p>允许控制台和已接入的 Agent 在本次会话中检查系统信息、运行时间和磁盘用量。</p>
          <label v-if="!embedded"
            >SSH 用户名<input
              v-model.trim="username"
              required
              maxlength="63"
              pattern="[a-zA-Z_][a-zA-Z0-9_.\-]{0,62}"
              :placeholder="state.demo ? '例如 dev' : '远端已有的账户名'"
          /></label>
          <button class="primary" :disabled="changing || (!embedded && !username)">
            <ShieldCheck />授权只读检查
          </button>
        </form>
        <template v-else-if="device.manual">
          <h3><Hand />已由你接管</h3>
          <p>
            网关已暂停向这台设备派发任务。{{
              state.demo
                ? '演示设备不提供真实 SSH 登录。'
                : embedded
                  ? '请确认设备端已允许 SSH 终端，且本机 SSH 服务已启动。'
                  : '请在本机终端中执行下方命令，退出 SSH 后再交还控制。'
            }}
          </p>
          <button class="outline" v-if="embedded" :disabled="busy" @click="terminalDevice = device">
            <Terminal />打开 SSH 终端
          </button>
          <ShellTerminal
            v-if="embedded && terminalDevice"
            :key="session"
            :device="terminalDevice"
            @retry="session++"
            @close="closeTerminal"
          />
          <div v-if="!state.demo && !embedded" class="output-box">
            <pre>{{ login }}</pre>
            <button @click="copy('login', login)">
              {{ copied === 'login' ? '已复制' : '复制 SSH 命令' }}
            </button>
          </div>
          <button class="primary" :disabled="changing || busy" @click="control('release')">
            交还控制
          </button>
        </template>
        <template v-else>
          <h3><Activity />只读检查</h3>
          <div class="checks">
            <button
              v-for="(label, key) in checks"
              :key="key"
              :aria-pressed="key === check"
              @click="check = key"
            >
              <component :is="icons[key]" />{{ label }}
            </button>
          </div>
          <div class="actions">
            <button class="primary" :disabled="busy || changing" @click="run">
              <LoaderCircle v-if="busy" class="spin" /><Play v-else />{{ busy ? '执行中' : '执行检查' }}
            </button>
            <button class="outline" :disabled="changing" @click="control('manual')">
              <Hand />人工接管
            </button>
          </div>
          <div class="output-box" aria-live="polite">
            <div class="term-bar">
              <span class="mac-dots" aria-hidden="true"><i /><i /><i /></span>
              <Terminal />{{ state.demo ? '模拟输出' : embedded ? '设备输出' : 'SSH 输出' }}
              <button v-if="latest?.output" aria-label="复制输出" @click="copy('result', latest.output)">
                <Check v-if="copied === 'result'" /><Copy v-else />
              </button>
            </div>
            <pre v-if="busy">正在执行检查…</pre>
            <template v-else-if="latest">
              <pre
                >{{ embedded ? checks[latest.check] : '$ ' + latest.command
                }}{{ '\n' + latest.output }}</pre>
              <small :class="latest.status"
                >{{ statuses[latest.status] }} · {{ latest.actor }}</small
              ></template
            >
            <pre v-else class="muted">等待执行检查…</pre>
          </div>
        </template>
        <div v-if="device.user" class="foot">
          <span><ShieldCheck />本次会话已授权</span
          ><button :disabled="changing" @click="control('revoke')">撤销授权</button>
        </div>
        <button class="unpair" v-if="embedded" @click="$emit('forget', device)">解除配对</button>
      </aside>
    </div>
  </main>
  <dialog ref="help" aria-label="接入说明">
    <div class="title">
      <h2>接入说明</h2>
      <button aria-label="关闭" @click="help?.close()"><X /></button>
    </div>
    <h3>演示模式</h3>
    <p>
      设备、账号和输出均为模拟数据。可在本机终端运行 <code>ainet devices</code>，再用
      <code>ainet check rk3588 system</code> 模拟 Agent 调用。
    </p>
    <h3>配对设备</h3>
    <p>
      在管理端生成配对码，在设备端输入。配对后在管理端选择设备，授权本次只读检查。设备端允许 SSH
      连接后，人工接管时可以打开终端。
    </p>
    <h3>Agent 调用</h3>
    <p>
      使用 <code>ainet -agents</code> 启动，向可信工具单独提供
      <code>AINET_AGENT_TOKEN</code>。接管或撤销授权将阻止新任务，已发出的远端命令可能仍会完成。
    </p>
  </dialog>
</template>
