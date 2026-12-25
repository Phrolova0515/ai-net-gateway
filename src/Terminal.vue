<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { Maximize2, Minimize2, Minus, X } from '@lucide/vue'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { ownerKey, type Device } from './api'

const props = defineProps<{
  device: Device
  zIndex: number
  active: boolean
  minimized: boolean
  hidden: boolean
  tiled: boolean
  offset: number
}>()
const emit = defineEmits<{ close: []; minimize: []; focus: []; retry: [] }>()

const el = ref<HTMLElement>()
const screen = ref<HTMLElement>()
const user = ref('')
const password = ref('')
const challenge = ref<{ prompts: string[]; instruction: string }>()
const answers = ref<string[]>([])
const fingerprint = ref('')
const failure = ref('')
const busy = ref(false)
const ready = ref(false)
const maximized = ref(false)

const posX = ref(Math.max(24, Math.round((window.innerWidth - 760) / 2) + props.offset * 28))
const posY = ref(Math.max(64, Math.round((window.innerHeight - 520) / 2) + props.offset * 24))

let ws: WebSocket | undefined
let dragging = false
let dragOffsetX = 0
let dragOffsetY = 0

const term = new Terminal({
  fontSize: 13.5,
  fontFamily: "'SF Mono', ui-monospace, 'Cascadia Mono', Consolas, monospace",
  theme: { background: '#16181d', foreground: '#ebedf5', cursor: '#0a84ff' },
})
const fit = new FitAddon()
term.loadAddon(fit)

function clampBounds() {
  const vw = window.innerWidth
  const vh = window.innerHeight
  const width = el.value?.offsetWidth || 760
  const minVisibleW = Math.min(width, Math.max(200, Math.min(320, vw - 24)))
  return {
    maxX: Math.max(12, vw - minVisibleW),
    maxY: Math.max(52, vh - 96),
  }
}

function clampPosition() {
  if (props.tiled || maximized.value || props.minimized || props.hidden) return
  const { maxX, maxY } = clampBounds()
  posX.value = Math.min(maxX, Math.max(12, posX.value))
  posY.value = Math.min(maxY, Math.max(52, posY.value))
}

function refit() {
  if (!ready.value || props.minimized || props.hidden) return
  requestAnimationFrame(() => {
    if (!ready.value || props.minimized || props.hidden) return
    fit.fit()
    send({ cols: term.cols, rows: term.rows })
  })
}

function syncFocus() {
  if (props.active && !props.minimized && !props.hidden) {
    if (ready.value) term.focus()
  } else if (document.activeElement && el.value?.contains(document.activeElement)) {
    term.blur()
  }
}

function scheduleFocus() {
  requestAnimationFrame(() => syncFocus())
}

function onWindowResize() {
  clampPosition()
  refit()
}

const resize = new ResizeObserver(() => refit())

const windowStyle = computed(() => {
  if (props.tiled) {
    return { zIndex: props.zIndex }
  }
  if (maximized.value) {
    return { zIndex: props.zIndex }
  }
  return {
    zIndex: props.zIndex,
    left: `${posX.value}px`,
    top: `${posY.value}px`,
  }
})

function send(payload: object) {
  if (ws && ws.readyState === WebSocket.OPEN) {
    ws.send(JSON.stringify(payload))
  }
}

function onWindowPointerDown(e: PointerEvent) {
  const target = e.target as HTMLElement
  if (target.closest('.light.close, .light.min')) return
  emit('focus')
  if (!target.closest('input, button, textarea')) {
    scheduleFocus()
  }
}

function onBarMouseDown(e: MouseEvent) {
  if ((e.target as HTMLElement).closest('button')) return
  e.preventDefault()
}

function startDrag(e: PointerEvent) {
  if (props.tiled || maximized.value) return
  if ((e.target as HTMLElement).closest('button')) return
  emit('focus')
  dragging = true
  dragOffsetX = e.clientX - posX.value
  dragOffsetY = e.clientY - posY.value
  window.addEventListener('pointermove', onDrag)
  window.addEventListener('pointerup', stopDrag)
}

function onDrag(e: PointerEvent) {
  if (!dragging) return
  const { maxX, maxY } = clampBounds()
  posX.value = Math.min(maxX, Math.max(12, e.clientX - dragOffsetX))
  posY.value = Math.min(maxY, Math.max(52, e.clientY - dragOffsetY))
}

function stopDrag() {
  dragging = false
  window.removeEventListener('pointermove', onDrag)
  window.removeEventListener('pointerup', stopDrag)
}

watch(
  () => [props.minimized, props.tiled, maximized.value, props.hidden] as const,
  async ([min, , , hid]) => {
    if (min || hid) {
      syncFocus()
      return
    }
    await nextTick()
    clampPosition()
    refit()
    scheduleFocus()
  },
)

watch(
  () => props.active,
  async (isActive) => {
    if (!isActive) {
      syncFocus()
      return
    }
    await nextTick()
    scheduleFocus()
  },
)

onMounted(() => {
  term.open(screen.value!)
  resize.observe(screen.value!)
  window.addEventListener('resize', onWindowResize)
  nextTick(() => clampPosition())
  term.onData((input) => {
    if (ready.value && props.active && !props.minimized && !props.hidden) {
      send({ input })
    }
  })
  term.onResize(({ cols, rows }) => {
    if (ready.value) send({ cols, rows })
  })
})

function connect() {
  if (busy.value) return
  busy.value = true
  failure.value = ''
  if (challenge.value) {
    send({ answers: answers.value })
    answers.value = []
    return
  }
  if (fingerprint.value) {
    send({ confirm: fingerprint.value, password: password.value })
    password.value = ''
    return
  }
  ws = new WebSocket('ws://' + location.host + '/terminal')
  ws.binaryType = 'arraybuffer'
  ws.onopen = () => {
    send({
      token: ownerKey(),
      device: props.device.id,
      user: user.value,
    })
  }
  ws.onmessage = (e) => {
    if (e.data instanceof ArrayBuffer) {
      term.write(new Uint8Array(e.data))
      return
    }
    const msg = JSON.parse(e.data)
    busy.value = false
    if (msg.error) failure.value = msg.error
    if (msg.fingerprint) fingerprint.value = msg.fingerprint
    if (msg.prompts) {
      challenge.value = msg
      answers.value = msg.prompts.map(() => '')
    }
    if (msg.ready) {
      challenge.value = undefined
      ready.value = true
      refit()
      requestAnimationFrame(() => syncFocus())
    }
  }
  ws.onclose = () => {
    answers.value = []
    password.value = ''
    busy.value = false
    failure.value ||= ready.value ? '终端会话已结束。' : '连接已关闭，请检查设备端设置后重试。'
    ready.value = false
  }
}

onUnmounted(() => {
  stopDrag()
  window.removeEventListener('resize', onWindowResize)
  ready.value = false
  resize.disconnect()
  if (ws) {
    ws.onmessage = ws.onopen = ws.onclose = null
    ws.close()
  }
  term.dispose()
})
</script>

<template>
  <section
    ref="el"
    v-show="!minimized"
    class="term-window"
    :class="{ active, ready, maximized: !tiled && maximized, tiled }"
    :style="windowStyle"
    role="dialog"
    :aria-label="'SSH · ' + device.name"
    @pointerdown="onWindowPointerDown"
  >
    <header
      class="term-window-bar"
      @mousedown="onBarMouseDown"
      @pointerdown="startDrag"
      @dblclick="!tiled && (maximized = !maximized)"
    >
      <div class="term-lights">
        <button class="light close" type="button" title="关闭终端" aria-label="关闭终端" @click="emit('close')">
          <X />
        </button>
        <button class="light min" type="button" title="最小化（保持连接）" aria-label="最小化终端" @click="emit('minimize')">
          <Minus />
        </button>
        <button
          v-if="!tiled"
          class="light max"
          type="button"
          :title="maximized ? '还原大小' : '最大化'"
          :aria-label="maximized ? '还原终端大小' : '最大化终端'"
          @click="maximized = !maximized"
        >
          <Minimize2 v-if="maximized" /><Maximize2 v-else />
        </button>
      </div>
      <div class="term-window-title">
        <i class="term-dot" :class="{ online: ready, err: !!failure }" />
        <strong>SSH · {{ device.name }}</strong>
        <small>{{ device.ip }}</small>
      </div>
    </header>

    <div class="term-window-body">
      <div v-if="failure" class="enrollment term-form">
        <div class="alert">{{ failure }}</div>
        <button class="outline" type="button" @click="emit('retry')">重新连接</button>
      </div>
      <form v-else-if="!ready" class="enrollment term-form" @submit.prevent="connect">
        <template v-if="challenge">
          <p>来自 {{ device.name }} 的 SSH 认证请求</p>
          <p v-if="challenge.instruction">{{ challenge.instruction }}</p>
          <label v-for="(prompt, i) in challenge.prompts" :key="i">
            {{ prompt || '认证信息' }}
            <input v-model="answers[i]" type="password" autocomplete="off" required :disabled="busy" />
          </label>
        </template>
        <label v-else-if="!fingerprint"
          >设备 SSH 用户名<input
            v-model.trim="user"
            :disabled="busy"
            pattern="[a-zA-Z_][a-zA-Z0-9_.\-]{0,62}"
            required
            autofocus
        /></label>
        <template v-else>
          <p>请通过可信渠道核对 {{ device.name }} 的 SSH 主机指纹，确认一致后再输入密码。</p>
          <code class="paircode">{{ fingerprint }}</code>
          <label
            >{{ user }} 的 SSH 密码<input
              type="password"
              required
              autocomplete="off"
              :disabled="busy"
              v-model="password"
          /></label>
        </template>
        <button class="primary" :disabled="busy">
          {{
            busy ? '正在连接…' : challenge ? '提交认证' : fingerprint ? '确认指纹并登录' : '获取主机指纹'
          }}
        </button>
      </form>
      <div v-show="ready" class="ssh-screen" ref="screen"></div>
    </div>
  </section>
</template>
