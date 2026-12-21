<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { X } from '@lucide/vue'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { ownerKey, type Device } from './api'
const props = defineProps<{ device: Device }>()
defineEmits<{ close: [] }>()
const modal = ref<HTMLDialogElement>()
const screen = ref<HTMLElement>()
const user = ref('')
const password = ref('')
const fingerprint = ref('')
const failure = ref('')
const busy = ref(false)
const ready = ref(false)
let ws: WebSocket | undefined
const term = new Terminal({
  fontSize: 13.5,
  fontFamily: "'SF Mono', ui-monospace, 'Cascadia Mono', Consolas, monospace",
  theme: { background: '#16181d', foreground: '#ebedf5', cursor: '#0a84ff' },
})
const fit = new FitAddon()
term.loadAddon(fit)
const resize = new ResizeObserver(() => {
  if (ready.value) fit.fit()
})
function send(payload: object) {
  if (ws && ws.readyState === WebSocket.OPEN) {
    ws.send(JSON.stringify(payload))
  }
}
function reset() {
  ws?.close()
  ws = undefined
  failure.value = ''
  fingerprint.value = ''
  password.value = ''
  busy.value = false
  ready.value = false
}
onMounted(() => {
  modal.value!.showModal()
  term.open(screen.value!)
  resize.observe(screen.value!)
  term.onData((input) => {
    if (ready.value) send({ input })
  })
  term.onResize(({ cols, rows }) => {
    if (ready.value) send({ cols, rows })
  })
})
function connect() {
  if (busy.value) return
  busy.value = true
  failure.value = ''
  if (fingerprint.value) {
    send({ confirm: fingerprint.value, password: password.value })
    password.value = ''
    return
  }
  ws = new WebSocket('ws://' + location.host + '/terminal')
  ws.binaryType = 'arraybuffer'
  ws.onopen = () => {
    const dims = fit.proposeDimensions()
    send({
      token: ownerKey(),
      device: props.device.id,
      user: user.value,
      cols: dims?.cols || 0,
      rows: dims?.rows || 0,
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
    if (msg.ready) {
      ready.value = true
      requestAnimationFrame(() => {
        fit.fit()
        term.focus()
      })
    }
  }
  ws.onclose = () => {
    busy.value = false
    failure.value ||= ready.value ? '终端会话已结束。' : '连接已关闭，请检查设备端设置后重试。'
    ready.value = false
  }
}
onUnmounted(() => {
  resize.disconnect()
  ws?.close()
  term.dispose()
})
</script>
<template>
  <dialog ref="modal" :class="{ consoleWindow: ready }" @close="$emit('close')">
    <div class="title">
      <h2>SSH · {{ device.name }}</h2>
      <button aria-label="关闭终端" @click="modal?.close()"><X /></button>
    </div>
    <div v-if="failure" class="enrollment">
      <div class="alert">{{ failure }}</div>
      <button class="outline" type="button" @click="reset">重新连接</button>
    </div>
    <form v-else-if="!ready" class="enrollment" @submit.prevent="connect">
      <label v-if="!fingerprint"
        >设备 SSH 用户名<input
          v-model.trim="user"
          pattern="[a-zA-Z_][a-zA-Z0-9_.\-]{0,62}"
          required
          autofocus
      /></label>
      <template v-else>
        <p>请通过可信渠道核对 {{ device.name }} 的 SSH 主机指纹，确认一致后再输入密码。</p>
        <code class="paircode">{{ fingerprint }}</code>
        <label
          >{{ user }} 的 SSH 密码<input type="password" required autocomplete="off" v-model="password"
        /></label>
      </template>
      <button class="primary" :disabled="busy">
        {{ busy ? '正在连接…' : fingerprint ? '确认指纹并登录' : '获取主机指纹' }}
      </button>
    </form>
    <div v-show="ready" class="ssh-screen" ref="screen"></div>
  </dialog>
</template>
