import { ref } from 'vue'

export type Theme = 'light' | 'dark'

function initialTheme(): Theme {
  try {
    const saved = localStorage.getItem('ainet-theme')
    if (saved === 'light' || saved === 'dark') return saved
  } catch {
    // In restricted WebViews, keep the theme in memory.
  }
  return window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
}

export const theme = ref<Theme>(initialTheme())

export function applyTheme(next: Theme) {
  theme.value = next
  document.documentElement.dataset.theme = next
  try {
    localStorage.setItem('ainet-theme', next)
  } catch {
    // Ignore storage errors in restricted WebViews.
  }
}

export function toggleTheme() {
  applyTheme(theme.value === 'dark' ? 'light' : 'dark')
}

document.documentElement.dataset.theme = theme.value
