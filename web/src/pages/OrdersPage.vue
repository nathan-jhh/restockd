<script setup lang="ts">
// 订单页：锁单记录表格，实时推送新订单 / 状态变化；已锁单订单可直接扫码付款、跳转付款页或在站点取消
import { computed, h, onMounted, ref } from 'vue'
import { NAlert, NButton, NCard, NDataTable, NEllipsis, NIcon, NSpace, NTag, NText, type DataTableColumns } from 'naive-ui'
import { OpenOutline, QrCodeOutline, RefreshOutline } from '@vicons/ionicons5'
import { ordersApi } from '@/api'
import type { Order } from '@/api/types'
import { useAsync } from '@/composables/useAsync'
import { onLive } from '@/composables/useLive'
import { useSites } from '@/composables/useSites'
import { formatDateTime, isRecent } from '@/utils/format'
import { metaOf, orderStatusMeta } from '@/utils/labels'
import { upsertById } from '@/utils/list'
import { safeHttpUrl } from '@/utils/url'
import PageHeader from '@/components/PageHeader.vue'
import MoneyText from '@/components/MoneyText.vue'
import CycleLabel from '@/components/CycleLabel.vue'
import CancelOrderButton from '@/components/CancelOrderButton.vue'
import PayQRModal, { type PayQRTarget } from '@/components/PayQRModal.vue'
import TimeAgo from '@/components/TimeAgo.vue'

const RECENT_UNPAID_MS = 2 * 3600 * 1000

const orders = ref<Order[]>([])
const qrTarget = ref<PayQRTarget | null>(null)
const { siteNames } = useSites()
const { loading, run } = useAsync(async () => {
  orders.value = await ordersApi.list(200)
  return orders.value
})

const hasPayableQR = (row: Order) =>
  row.status === 'placed' && Boolean(safeHttpUrl(row.result?.pay_url) || row.result?.pay_qrs?.length)

const openQR = (row: Order) => {
  qrTarget.value = { order: row }
}

const syncOrder = (order: Order) => {
  orders.value = upsertById(orders.value, order, { prepend: true })
  if (qrTarget.value?.order?.id === order.id) {
    qrTarget.value = { order }
  }
}

// 实时推送：按 id 更新，新订单插到最前
onLive('order', (order) => {
  syncOrder(order)
})

const recentPlaced = computed(() =>
  orders.value.filter((o) => hasPayableQR(o) && isRecent(o.created_at, RECENT_UNPAID_MS)).slice(0, 3),
)

const ellipsis = (text: string, maxWidth: number) => h(NEllipsis, { style: `max-width: ${maxWidth}px` }, { default: () => text })

const columns = computed<DataTableColumns<Order>>(() => [
  { title: '时间', key: 'created_at', width: 160, render: (row) => formatDateTime(row.created_at) },
  { title: '站点', key: 'site_id', width: 110, render: (row) => siteNames.value[row.site_id] ?? row.site_id },
  { title: '商品', key: 'product_name', minWidth: 180, render: (row) => ellipsis(row.product_name || row.product_id, 260) },
  {
    title: '周期 × 数量',
    key: 'cycle',
    width: 100,
    render: (row) => h('span', null, [h(CycleLabel, { cycle: row.spec.cycle }), ` × ${row.spec.qty}`]),
  },
  { title: '优惠码', key: 'coupon', width: 90, render: (row) => row.spec.coupon || '-' },
  {
    title: '状态',
    key: 'status',
    width: 90,
    render: (row) => {
      const meta = metaOf(orderStatusMeta, row.status)
      return h(NTag, { type: meta.type, size: 'small', bordered: false }, { default: () => meta.label })
    },
  },
  { title: '金额', key: 'total', width: 100, render: (row) => h(MoneyText, { money: row.result?.total, strong: true }) },
  {
    title: '订单 / 账单',
    key: 'order_id',
    width: 120,
    render: (row) => {
      const parts = [row.result?.order_id, row.result?.invoice_id].filter((item): item is string => Boolean(item))
      return parts.length ? parts.join(' / ') : '-'
    },
  },
  {
    title: '支付',
    key: 'pay_url',
    width: 150,
    render: (row) => {
      if (!hasPayableQR(row)) return '-'
      const btns = [
        h(
          NButton,
          { size: 'tiny', type: 'primary', onClick: () => openQR(row) },
          { default: () => '扫码', icon: () => h(NIcon, null, { default: () => h(QrCodeOutline) }) },
        ),
      ]
      const safePay = safeHttpUrl(row.result?.pay_url)
      if (safePay) {
        btns.push(
          h(
            NButton,
            { tag: 'a', href: safePay, target: '_blank', rel: 'noopener noreferrer', size: 'tiny', type: 'primary', secondary: true },
            { default: () => '链接', icon: () => h(NIcon, null, { default: () => h(OpenOutline) }) },
          ),
        )
      }
      return h(NSpace, { size: 6, wrap: false }, { default: () => btns })
    },
  },
  {
    title: '操作',
    key: 'actions',
    width: 90,
    render: (row) => h(CancelOrderButton, { order: row, onCancelled: (order: Order) => syncOrder(order) }),
  },
  { title: '耗时', key: 'duration_ms', width: 80, render: (row) => `${row.duration_ms} ms` },
  {
    title: '错误 / 信息',
    key: 'error',
    minWidth: 160,
    render: (row) => {
      if (row.error) return h(NText, { type: 'error' }, { default: () => ellipsis(row.error ?? '', 240) })
      if (row.result?.message) return h(NText, { depth: 3 }, { default: () => ellipsis(row.result.message ?? '', 240) })
      return '-'
    },
  },
])

const pagination = { pageSize: 20 }

onMounted(() => {
  void run()
})
</script>

<template>
  <div class="page">
    <PageHeader title="订单" subtitle="自动 / 手动锁单的执行记录">
      <n-button :loading="loading" @click="run()">
        <template #icon><n-icon><RefreshOutline /></n-icon></template>
        刷新
      </n-button>
    </PageHeader>

    <n-alert v-if="recentPlaced.length > 0" type="success" :bordered="false" style="margin-bottom: 12px" title="近期锁单待付款">
      <div class="recent-list">
        <div v-for="item in recentPlaced" :key="item.id" class="recent-row">
          <div class="recent-info">
            <n-text strong>[{{ siteNames[item.site_id] ?? item.site_id }}] {{ item.product_name || item.product_id }}</n-text>
            <n-text depth="3" style="font-size: 12px">
              <MoneyText :money="item.result?.total" strong /> · <TimeAgo :value="item.created_at" />
              <template v-if="item.result?.pay_qrs?.length"> · {{ item.result.pay_qrs.map((q) => q.label).join(' / ') }}</template>
            </n-text>
          </div>
          <n-space :size="8">
            <n-button size="small" type="primary" @click="openQR(item)">
              <template #icon><n-icon><QrCodeOutline /></n-icon></template>
              扫码付款
            </n-button>
            <n-button v-if="safeHttpUrl(item.result?.pay_url)" tag="a" :href="safeHttpUrl(item.result?.pay_url)" target="_blank" rel="noopener noreferrer" size="small" secondary>
              打开链接
            </n-button>
          </n-space>
        </div>
      </div>
    </n-alert>

    <n-card size="small">
      <n-data-table
        :columns="columns"
        :data="orders"
        :loading="loading"
        :pagination="pagination"
        :row-key="(row: Order) => row.id"
        :scroll-x="1080"
        size="small"
      />
    </n-card>

    <PayQRModal :target="qrTarget" @close="qrTarget = null" @updated="syncOrder" />
  </div>
</template>

<style scoped>
.recent-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-top: 6px;
}
.recent-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}
.recent-info {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
</style>
