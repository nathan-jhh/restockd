// 路由：history 模式；未登录访问任意页跳登录
import { createRouter, createWebHistory, type RouteRecordRaw } from 'vue-router'
import { setUnauthorizedHandler } from '@/api/client'
import { loadQuery, saveQuery } from '@/utils/savedQuery'

// 商品页筛选记忆：product 是事件流直达抽屉的一次性参数，不记忆
const PRODUCTS_QUERY_EXCLUDE = ['product'] as const

const routes: RouteRecordRaw[] = [
  { path: '/login', name: 'login', component: () => import('@/pages/LoginPage.vue'), meta: { public: true } },
  {
    path: '/',
    component: () => import('@/layouts/MainLayout.vue'),
    children: [
      { path: '', name: 'dashboard', component: () => import('@/pages/DashboardPage.vue'), meta: { title: '概览' } },
      {
        path: 'products',
        name: 'products',
        component: () => import('@/pages/ProductsPage.vue'),
        meta: { title: '商品' },
        // 不带参数进入（侧栏、返回链接）时恢复上次的筛选；带参数的链接照常生效
        beforeEnter: (to) => {
          if (Object.keys(to.query).length > 0) return true
          const saved = loadQuery('products')
          return saved ? { path: to.path, query: saved, hash: to.hash, replace: true } : true
        },
      },
      { path: 'restocks', name: 'restocks', component: () => import('@/pages/RestocksPage.vue'), meta: { title: '补货统计' } },
      { path: 'watches', name: 'watches', component: () => import('@/pages/WatchesPage.vue'), meta: { title: '关注与锁单' } },
      { path: 'accounts', name: 'accounts', component: () => import('@/pages/AccountsPage.vue'), meta: { title: '账号' } },
      { path: 'orders', name: 'orders', component: () => import('@/pages/OrdersPage.vue'), meta: { title: '订单' } },
      { path: 'challenges', name: 'challenges', component: () => import('@/pages/ChallengesPage.vue'), meta: { title: '人工验证' } },
      { path: 'sites', name: 'sites', component: () => import('@/pages/SitesPage.vue'), meta: { title: '站点' } },
      { path: 'settings', name: 'settings', component: () => import('@/pages/SettingsPage.vue'), meta: { title: '设置' } },
    ],
  },
  { path: '/:pathMatch(.*)*', redirect: '/' },
]

export const router = createRouter({ history: createWebHistory(), routes })

setUnauthorizedHandler(() => {
  if (router.currentRoute.value.name !== 'login') {
    void router.push({ name: 'login', query: { redirect: router.currentRoute.value.fullPath } })
  }
})

router.afterEach((to) => {
  if (to.name === 'products') saveQuery('products', to.query, PRODUCTS_QUERY_EXCLUDE)
  const title = to.meta.title as string | undefined
  document.title = title ? `${title} · restockd` : 'restockd'
})
