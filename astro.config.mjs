import { defineConfig } from 'astro/config';
import { unified } from '@astrojs/markdown-remark';
import starlight from '@astrojs/starlight';
import { sidebar } from './sidebar.mjs';
import { pages, release, shots } from './scripts/markdown.mjs';

const base = '/brine';

export default defineConfig({
  site: 'https://umayr.github.io',
  base,
  trailingSlash: 'always',
  markdown: { processor: unified({ remarkPlugins: [release], rehypePlugins: [[shots, { base }], [pages, { base }]] }) },
  integrations: [
    starlight({
      title: 'brine',
      description: 'A typed, safe way to run your container stacks.',
      logo: { src: './src/assets/logo.png', alt: '' },
      favicon: '/favicon.png',
      social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/umayr/brine' }],
      editLink: { baseUrl: 'https://github.com/umayr/brine/edit/site/' },
      customCss: ['./src/styles/brine.css'],
      sidebar,
      expressiveCode: {
        themes: ['github-dark-default', 'github-light-default'],
        styleOverrides: { borderRadius: '0.375rem', codeFontFamily: "'IBM Plex Mono', ui-monospace, monospace", codeBackground: ['#141414', '#ffffff'], borderColor: ['#2a2a2a', '#e3e3e3'], frames: { shadowColor: 'transparent' } },
      },
    }),
  ],
});
