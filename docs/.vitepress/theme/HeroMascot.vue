<script setup lang="ts">
// The mascot drawn inline so its head burns. Behind the head, three copies
// of its flame shape (deep red, orange, yellow-white) are pushed around by
// noise that scrolls upward, the way heat rises, so their edges lick and
// tear like fire. The head flickers and sways from its base, and embers
// and a pulsing glow rise from it.
import raw from '../../public/mascot.svg?raw'

const path = (id: string) => raw.match(new RegExp(`id="${id}"[^>]* d="([^"]+)"`))![1]
const head = path('mascot')
const face = path('face')
const place = 'translate(30 30) scale(1.15)'

// Embers: [left %, delay s, duration s, size px, drift px, hue].
const embers = Array.from({ length: 7 }, (_, i) => {
  const r = (n: number) => ((i * 9301 + n * 49297) % 233280) / 233280
  return [
    30 + r(1) * 42,
    r(2) * 6,
    4 + r(3) * 3,
    2 + Math.round(r(4) * 5),
    -30 + r(5) * 60,
    r(6) > 0.6 ? 'hot' : r(6) > 0.25 ? 'warm' : 'red',
  ] as const
})
</script>

<template>
  <div class="hero-mascot">
    <div class="glow" />
    <div class="glow core" />
    <svg class="flame" viewBox="-30 -90 500 590" role="img" aria-label="hotgraft mascot">
      <defs>
        <!-- Rising noise: the turbulence is scrolled up, then bends the shape. -->
        <filter id="hg-fire-1" x="-25%" y="-45%" width="150%" height="170%">
          <feTurbulence type="fractalNoise" baseFrequency="0.011 0.028" numOctaves="3" seed="2" stitchTiles="stitch" result="n" />
          <feOffset in="n" dy="0" result="m">
            <animate attributeName="dy" from="0" to="-600" dur="8s" repeatCount="indefinite" />
          </feOffset>
          <feDisplacementMap in="SourceGraphic" in2="m" scale="22" xChannelSelector="R" yChannelSelector="G" />
          <feGaussianBlur stdDeviation="4" />
        </filter>
        <filter id="hg-fire-2" x="-25%" y="-45%" width="150%" height="170%">
          <feTurbulence type="fractalNoise" baseFrequency="0.016 0.04" numOctaves="3" seed="7" stitchTiles="stitch" result="n" />
          <feOffset in="n" dy="0" result="m">
            <animate attributeName="dy" from="0" to="-600" dur="6s" repeatCount="indefinite" />
          </feOffset>
          <feDisplacementMap in="SourceGraphic" in2="m" scale="16" xChannelSelector="R" yChannelSelector="G" />
          <feGaussianBlur stdDeviation="2" />
        </filter>
        <filter id="hg-fire-3" x="-25%" y="-45%" width="150%" height="170%">
          <feTurbulence type="fractalNoise" baseFrequency="0.022 0.055" numOctaves="2" seed="13" stitchTiles="stitch" result="n" />
          <feOffset in="n" dy="0" result="m">
            <animate attributeName="dy" from="0" to="-600" dur="4.5s" repeatCount="indefinite" />
          </feOffset>
          <feDisplacementMap in="SourceGraphic" in2="m" scale="10" xChannelSelector="R" yChannelSelector="G" />
          <feGaussianBlur stdDeviation="1" />
        </filter>
        <linearGradient id="hg-fire-red" x1="0" y1="1" x2="0" y2="0">
          <stop offset="0" stop-color="#ff3d00" />
          <stop offset="0.6" stop-color="#ff5a00" />
          <stop offset="1" stop-color="#d81e00" stop-opacity="0.15" />
        </linearGradient>
        <linearGradient id="hg-fire-orange" x1="0" y1="1" x2="0" y2="0">
          <stop offset="0" stop-color="#ffb020" />
          <stop offset="0.55" stop-color="#ff8a00" />
          <stop offset="1" stop-color="#ff5a00" stop-opacity="0.3" />
        </linearGradient>
        <linearGradient id="hg-fire-yellow" x1="0" y1="1" x2="0" y2="0">
          <stop offset="0" stop-color="#fff3b0" />
          <stop offset="0.5" stop-color="#ffd24d" />
          <stop offset="1" stop-color="#ffb020" stop-opacity="0.2" />
        </linearGradient>
        <radialGradient id="hg-head-heat" cx="0.5" cy="0.85" r="0.8">
          <stop offset="0" stop-color="#ffcf4d" stop-opacity="0.3" />
          <stop offset="1" stop-color="#ffcf4d" stop-opacity="0" />
        </radialGradient>
      </defs>

      <g class="tongue red" filter="url(#hg-fire-1)">
        <path :d="head" :transform="place" fill="url(#hg-fire-red)" />
      </g>
      <g class="tongue orange" filter="url(#hg-fire-2)">
        <path :d="head" :transform="place" fill="url(#hg-fire-orange)" />
      </g>
      <g class="tongue yellow" filter="url(#hg-fire-3)">
        <path :d="head" :transform="place" fill="url(#hg-fire-yellow)" />
      </g>

      <g class="head">
        <path :d="face" :transform="place" fill="#FFFFFF" />
        <path :d="head" :transform="place" fill="#FF7900" fill-rule="evenodd" />
        <path class="heat" :d="head" :transform="place" fill="url(#hg-head-heat)" fill-rule="evenodd" />
      </g>
    </svg>
    <span
      v-for="(e, i) in embers"
      :key="i"
      class="ember"
      :class="e[5]"
      :style="{
        left: e[0] + '%',
        animationDelay: e[1] + 's',
        animationDuration: e[2] + 's',
        width: e[3] + 'px',
        height: e[3] + 'px',
        '--drift': e[4] + 'px',
      }"
    />
  </div>
</template>

<style scoped>
.hero-mascot {
  position: relative;
  width: 250px;
  height: 295px;
}
@media (min-width: 960px) {
  .hero-mascot { width: 340px; height: 400px; }
}
.flame {
  position: relative;
  width: 100%;
  height: 100%;
  overflow: visible;
  animation: float 6s ease-in-out infinite;
}
.flame g {
  transform-box: fill-box;
  transform-origin: 50% 100%;
}

/* The head sways from its base and its heat flickers. */
.head {
  animation: sway 4s ease-in-out infinite;
  filter: drop-shadow(0 0 14px rgba(255, 110, 0, 0.4));
}
.heat {
  mix-blend-mode: screen;
  animation: heat-fade 3.5s ease-in-out infinite;
}

/* Tongues of fire, each licking upward at its own pace. */
.tongue.red { opacity: 0.35; animation: lick-red 3.2s ease-in-out infinite; }
.tongue.orange { opacity: 0.55; animation: lick-orange 2.4s ease-in-out infinite; }
.tongue.yellow { opacity: 0.4; animation: lick-yellow 1.8s ease-in-out infinite; mix-blend-mode: screen; }

/* Light thrown on the page */
.glow {
  position: absolute;
  inset: 10% 2% 0;
  border-radius: 50%;
  background: radial-gradient(circle at 50% 60%, rgba(255, 98, 0, 0.6), rgba(255, 150, 30, 0.18) 55%, transparent 72%);
  filter: blur(42px);
  animation: flicker 5s ease-in-out infinite;
}
.glow.core {
  inset: 35% 22% 10%;
  background: radial-gradient(circle, rgba(255, 210, 90, 0.55), transparent 70%);
  filter: blur(28px);
  animation: flicker 3.6s ease-in-out infinite reverse;
}

/* Embers rise, drift, cool and fade. */
.ember {
  position: absolute;
  bottom: 50%;
  border-radius: 50%;
  opacity: 0;
  pointer-events: none;
  animation-name: rise;
  animation-timing-function: cubic-bezier(0.3, 0.6, 0.5, 1);
  animation-iteration-count: infinite;
  z-index: 2;
}
.ember.hot { background: radial-gradient(circle, #fffbe0, #ffd24d 50%, transparent 72%); box-shadow: 0 0 8px 2px rgba(255, 210, 77, 0.6); }
.ember.warm { background: radial-gradient(circle, #ffd27a, #ff7900 60%, transparent 72%); box-shadow: 0 0 6px 1px rgba(255, 121, 0, 0.5); }
.ember.red { background: radial-gradient(circle, #ff8a3d, #e03000 60%, transparent 72%); }

@keyframes float {
  0%, 100% { transform: translateY(0); }
  50% { transform: translateY(-10px); }
}
@keyframes sway {
  0%, 100% { transform: skewX(0deg) scale(1, 1); }
  30% { transform: skewX(-0.7deg) scale(0.998, 1.006); }
  70% { transform: skewX(0.7deg) scale(0.998, 1.008); }
}
@keyframes lick-red {
  0%, 100% { transform: scale(1.05, 1.07) skewX(0deg); }
  30% { transform: scale(1.04, 1.11) skewX(-1.5deg); }
  65% { transform: scale(1.06, 1.06) skewX(1.2deg); }
}
@keyframes lick-orange {
  0%, 100% { transform: scale(1.025, 1.035) skewX(0.5deg); }
  40% { transform: scale(1.02, 1.07) skewX(-1deg); }
  70% { transform: scale(1.03, 1.03) skewX(1deg); }
}
@keyframes lick-yellow {
  0%, 100% { transform: scale(0.94, 0.97) translateY(-1%) skewX(-0.5deg); }
  50% { transform: scale(0.93, 1.01) translateY(-2%) skewX(0.8deg); }
}
@keyframes heat {
  0% { opacity: 0.9; }
  20% { opacity: 0.6; }
  35% { opacity: 1; }
  60% { opacity: 0.7; }
  80% { opacity: 0.95; }
}
@keyframes heat-fade {
  0%, 100% { filter: brightness(1); }
  50% { filter: brightness(1.08); }
}
@keyframes flicker {
  0%, 100% { opacity: 0.8; transform: scale(1); }
  30% { opacity: 0.92; transform: scale(1.02); }
  60% { opacity: 0.78; transform: scale(0.995); }
  80% { opacity: 0.9; transform: scale(1.015); }
}
@keyframes rise {
  0% { opacity: 0; transform: translate(0, 0) scale(1); }
  10% { opacity: 1; }
  50% { transform: translate(calc(var(--drift) * 0.4), -90px) scale(0.8); }
  100% { opacity: 0; transform: translate(var(--drift), -180px) scale(0.2); }
}
@media (prefers-reduced-motion: reduce) {
  .flame, .flame g, .glow, .heat { animation: none; }
  .tongue, .ember { display: none; }
}
</style>
