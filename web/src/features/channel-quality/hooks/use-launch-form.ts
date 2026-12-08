/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useQuery } from '@tanstack/react-query'
import { useCallback, useState } from 'react'

import { searchChannels } from '@/features/channels/api'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { requireServerSuccess } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import {
  buildTarget,
  claudeModels,
  isTestable,
  preferredModel,
  type LaunchForm,
} from '../lib/launch'
import { DEFAULT_OPTIONS } from '../lib/presets'
import type { QualityOptions } from '../types'

const SUGGESTED_MODELS = [
  'claude-opus-5-5',
  'claude-sonnet-5-5',
  'claude-haiku-5-5',
]

function useFormState(initial: Partial<LaunchForm>) {
  const [form, setForm] = useState<LaunchForm>({
    kind: 'channel',
    channelId: '',
    baseUrl: '',
    key: '',
    name: '',
    models: '',
    proxy: '',
    officialKey: '',
    officialBaseUrl: '',
    options: DEFAULT_OPTIONS,
    ...initial,
  })
  const update = useCallback(
    (change: Partial<LaunchForm>) =>
      setForm((current) => ({ ...current, ...change })),
    []
  )
  const updateOptions = useCallback(
    (change: Partial<QualityOptions>) =>
      setForm((current) => ({
        ...current,
        options: { ...current.options, ...change },
      })),
    []
  )
  return { form, update, updateOptions }
}

export function useLaunchForm(initialChannelId: number | undefined) {
  const user = useAuthStore((s) => s.auth.user)
  // Naming an address or a key of one's own takes this permission.
  const canTestCustom = hasPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.CHANNEL,
    ADMIN_PERMISSION_ACTIONS.SENSITIVE_WRITE
  )
  const state = useFormState({
    channelId: initialChannelId ? String(initialChannelId) : '',
  })
  const { form } = state

  const channelsQuery = useQuery({
    queryKey: ['channel-quality', 'channels'],
    queryFn: async () => {
      const response = await searchChannels({
        model: 'claude',
        p: 1,
        page_size: 100,
      })
      return (requireServerSuccess(response).data?.items ?? []).filter(
        isTestable
      )
    },
  })
  const channels = channelsQuery.data ?? []
  const channel = channels.find((item) => String(item.id) === form.channelId)
  const isChannel = form.kind === 'channel'
  const models =
    isChannel && channel ? claudeModels(channel.models) : SUGGESTED_MODELS

  return {
    ...state,
    canTestCustom,
    channels,
    /** Model names worth offering. */
    models,
    /** The model a saved channel is tested with when none is named. */
    defaultModel: isChannel && channel ? preferredModel(models) : '',
    target: buildTarget(form, channel),
  }
}

export type LaunchFormState = ReturnType<typeof useLaunchForm>

/** The form of the public page. It suggests testing the site it belongs to. */
export function useVisitorLaunchForm(): LaunchFormState {
  const state = useFormState({
    kind: 'visitor',
    baseUrl: window.location.origin,
  })
  return {
    ...state,
    canTestCustom: false,
    channels: [],
    models: SUGGESTED_MODELS,
    defaultModel: '',
    target: buildTarget(state.form, undefined),
  }
}
