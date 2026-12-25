import { defineConfig } from 'vitepress'

const repo = 'https://github.com/hamdiwanis/hotgraft'

export default defineConfig({
    title: 'hotgraft',
    description: 'Hot reload for Go. Save a file and the running program picks up the new code, with all its state.',
    base: '/hotgraft/',
    lang: 'en-US',
    cleanUrls: true,
    lastUpdated: true,
    srcExclude: ['README.md'],
    head: [
      ['link', { rel: 'icon', type: 'image/svg+xml', href: '/hotgraft/mascot.svg' }],
      ['meta', { name: 'theme-color', content: '#ff7900' }],
      ['meta', { property: 'og:type', content: 'website' }],
      ['meta', { property: 'og:title', content: 'hotgraft: hot reload for Go' }],
      ['meta', { property: 'og:description', content: 'Save a file and your running Go program picks up the new code in about 50 ms, with all its state.' }],
      ['meta', { property: 'og:image', content: 'https://hamdiwanis.github.io/hotgraft/social-preview.png' }],
      ['meta', { property: 'og:image:width', content: '1280' }],
      ['meta', { property: 'og:image:height', content: '640' }],
      ['meta', { property: 'og:url', content: 'https://hamdiwanis.github.io/hotgraft/' }],
      ['meta', { name: 'twitter:card', content: 'summary_large_image' }],
      ['meta', { name: 'twitter:image', content: 'https://hamdiwanis.github.io/hotgraft/social-preview.png' }],
    ],
    markdown: {
      theme: { light: 'github-light', dark: 'github-dark' },
    },
    themeConfig: {
      logo: '/logo.svg',
      siteTitle: false,
      nav: [
        { text: 'Guide', link: '/getting-started', activeMatch: '^/(getting-started|guide/)' },
        { text: 'Internals', link: '/internals/how-it-works', activeMatch: '^/internals/' },
        { text: 'Project', link: '/project/contributing', activeMatch: '^/project/' },
        {
          text: 'v0.5.0',
          items: [
            { text: 'Changelog', link: '/project/changelog' },
            { text: 'Releases', link: `${repo}/releases` },
          ],
        },
      ],
      sidebar: [
        {
          text: 'Introduction',
          items: [
            { text: 'Getting started', link: '/getting-started' },
          ],
        },
        {
          text: 'Guide',
          items: [
            { text: 'What patches live', link: '/guide/what-patches-live' },
            { text: 'Real projects', link: '/guide/projects' },
            { text: 'Tests on save', link: '/guide/hgo-test' },
            { text: 'Debugging', link: '/guide/debugging' },
            { text: 'Editors', link: '/guide/editors' },
            { text: 'Command reference', link: '/guide/cli' },
            { text: 'Troubleshooting', link: '/guide/troubleshooting' },
          ],
        },
        {
          text: 'Internals',
          items: [
            { text: 'How it works', link: '/internals/how-it-works' },
            { text: 'Changed signatures', link: '/internals/signatures' },
            { text: 'Memory and safety', link: '/internals/memory-and-safety' },
            { text: 'Platforms', link: '/internals/platforms' },
            { text: 'Go versions', link: '/internals/go-versions' },
          ],
        },
        {
          text: 'Project',
          items: [
            { text: 'Releases and support', link: '/project/releases' },
            { text: 'Testing', link: '/project/testing' },
            { text: 'Contributing', link: '/project/contributing' },
            { text: 'Security', link: '/project/security' },
            { text: 'Changelog', link: '/project/changelog' },
          ],
        },
      ],
      outline: { level: [2, 3], label: 'On this page' },
      search: { provider: 'local' },
      socialLinks: [{ icon: 'github', link: repo }],
      editLink: {
        pattern: `${repo}/edit/main/docs/:path`,
        text: 'Edit this page on GitHub',
      },
      footer: {
        message: 'Released under the Apache-2.0 License.',
        copyright: 'Copyright © 2026 Hamdi Wanis',
      },
    },
})
