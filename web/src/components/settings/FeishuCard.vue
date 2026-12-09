<script setup lang="ts">
// 设置 · 飞书自定义机器人 Webhook 通知
import { NCard, NForm, NFormItem, NSwitch } from 'naive-ui'
import type { Settings } from '@/api/types'
import SecretInput from '@/components/SecretInput.vue'
import { URL_TEXT } from '@/utils/placeholders'

const model = defineModel<Settings['feishu']>({ required: true })
</script>

<template>
  <n-card title="飞书（Webhook 卡片）" size="small">
    <template #header-extra>
      <n-switch v-model:value="model.enabled" />
    </template>
    <n-form label-placement="top" size="small">
      <n-form-item label="Webhook 地址" :feedback="URL_TEXT.feishuHelp">
        <SecretInput v-model:value="model.webhook_url" :placeholder="URL_TEXT.feishuWebhook" />
      </n-form-item>
      <n-form-item label="签名密钥（可选）" feedback="机器人开启「签名校验」时填写，未开启留空">
        <SecretInput v-model:value="model.secret" placeholder="可选" />
      </n-form-item>
    </n-form>
  </n-card>
</template>
