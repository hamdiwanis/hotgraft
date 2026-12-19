import DefaultTheme from 'vitepress/theme'
import { h, onMounted, watch, nextTick } from 'vue'
import { useData, useRoute } from 'vitepress'
import HeroMascot from './HeroMascot.vue'
import HotDemo from './HotDemo.vue'
import './custom.css'

let seq = 0

// renderMermaid draws every Mermaid diagram on the page in the current color scheme.
async function renderMermaid(dark: boolean) {
  const els = document.querySelectorAll<HTMLElement>('.mermaid-diagram')
  if (!els.length) return
  const { default: mermaid } = await import('mermaid')
  mermaid.initialize({
    startOnLoad: false,
    theme: dark ? 'dark' : 'default',
    fontFamily: 'var(--vp-font-family-base)',
    themeVariables: dark
      ? { primaryColor: '#2a1d12', primaryBorderColor: '#ff8f26', lineColor: '#ff9a3d' }
      : { primaryColor: '#fff1e5', primaryBorderColor: '#ff7900', lineColor: '#e86a00' },
  })
  for (const el of els) {
    const { svg } = await mermaid.render(`mermaid-${++seq}`, decodeURIComponent(el.dataset.src!))
    el.innerHTML = svg
  }
}

// reveal fades home-page blocks in as they scroll into view.
let io: IntersectionObserver | undefined
function reveal() {
  if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) return
  io?.disconnect()
  io = new IntersectionObserver(
    (entries) => {
      for (const e of entries) {
        if (e.isIntersecting) {
          e.target.classList.add('hg-in')
          io!.unobserve(e.target)
        }
      }
    },
    { rootMargin: '0px 0px -8% 0px' },
  )
  document
    .querySelectorAll('.VPFeatures .item, .hg-home h2, .hg-home .hg-lead, .hg-step, .hg-compare > div, .hot-demo')
    .forEach((el, i) => {
      el.classList.add('hg-reveal')
      ;(el as HTMLElement).style.setProperty('--hg-delay', `${(i % 3) * 80}ms`)
      io!.observe(el)
    })
}

export default {
  extends: DefaultTheme,
  Layout: () => h(DefaultTheme.Layout, null, { 'home-hero-image': () => h(HeroMascot) }),
  enhanceApp({ app }) {
    app.component('HotDemo', HotDemo)
  },
  setup() {
    const { isDark } = useData()
    const route = useRoute()
    const draw = () =>
      nextTick(() => {
        renderMermaid(isDark.value)
        reveal()
      })
    onMounted(draw)
    watch(() => route.path, draw)
    watch(isDark, () => nextTick(() => renderMermaid(isDark.value)))
  },
}
