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
let ws: WebSocket
const term = new Terminal({ fontSize: 14, theme: { background: '#141c30' } })
const fit = new FitAddon()
term.loadAddon(fit)
const resize = new ResizeObserver(() => {
  if (ready.value) fit.fit()
})
onMounted(() => {
  modal.value!.showModal()
  term.open(screen.value!)
  resize.observe(screen.value!)
  term.onData((input) => {
    if (ready.value) ws.send(JSON.stringify({ input }))
  })
  term.onResize(({ cols, rows }) => {
    if (ready.value) ws.send(JSON.stringify({ cols, rows }))
  })
})
function connect() {
  if (busy.value) return
  busy.value = true
  if (fingerprint.value) {
    ws.send(JSON.stringify({ confirm: fingerprint.value, password: password.value }))
    password.value = ''
    return
  }
  ws = new WebSocket('ws://' + location.host + '/terminal')
  ws.binaryType = 'arraybuffer'
  ws.onopen = () =>
    ws.send(JSON.stringify({ token: ownerKey(), device: props.device.id, user: user.value }))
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
    <div v-if="failure" class="alert">{{ failure }}</div>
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
