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
import { Play, ScanSearch, Settings2, Square } from 'lucide-react'
import { motion, useReducedMotion } from 'motion/react'
import { type FormEvent, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'

import type { LaunchFormState } from '../hooks/use-launch-form'
import type { LaunchForm } from '../lib/launch'
import type { QualityTarget } from '../types'
import { AdvancedSettings } from './advanced-settings'
import { DecodeDialog } from './decode-dialog'
import { LaunchFields, ModelChips } from './launch-fields'
import { PresetCards } from './preset-cards'

export function LaunchPanel(props: {
  launch: LaunchFormState
  running: boolean
  anonymous: boolean
  onAnonymousChange: (anonymous: boolean) => void
  onStart: (target: QualityTarget) => void
  onStop: () => void
}) {
  const { t } = useTranslation()
  const reduced = useReducedMotion()
  const [settingsOpen, setSettingsOpen] = useState(true)
  const [decoderOpen, setDecoderOpen] = useState(false)
  const { form, update, canTestCustom, target } = props.launch
  const isVisitor = form.kind === 'visitor'

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault()
    if (!target || props.running) return
    // The results matter now. The settings stay one click away.
    setSettingsOpen(false)
    props.onStart(target)
  }

  return (
    <Card>
      <CardContent>
        <form
          autoComplete='off'
          className='flex flex-col gap-4'
          onSubmit={handleSubmit}
        >
          {!isVisitor && (
            <Tabs
              value={form.kind}
              onValueChange={(kind: LaunchForm['kind']) =>
                update({ kind, models: '' })
              }
            >
              <TabsList>
                <TabsTrigger value='channel'>{t('Saved channel')}</TabsTrigger>
                {canTestCustom && (
                  <TabsTrigger value='custom'>
                    {t('Custom endpoint')}
                  </TabsTrigger>
                )}
              </TabsList>
            </Tabs>
          )}
          <LaunchFields launch={props.launch} disabled={props.running} />

          <Collapsible
            open={settingsOpen}
            onOpenChange={setSettingsOpen}
            className='flex flex-col gap-4'
          >
            <CollapsibleContent className='CollapsibleContent'>
              <div className='-m-1 flex flex-col gap-3 p-1'>
                <ModelChips launch={props.launch} disabled={props.running} />
                <PresetCards launch={props.launch} disabled={props.running} />
                {!isVisitor && (
                  <AdvancedSettings
                    launch={props.launch}
                    disabled={props.running}
                    anonymous={props.anonymous}
                    onAnonymousChange={props.onAnonymousChange}
                  />
                )}
              </div>
            </CollapsibleContent>

            <div className='flex flex-wrap items-center gap-2.5'>
              {/* The keys keep the two from sharing one element: a click on Stop
                  would turn it into the submit button and start again. */}
              {props.running ? (
                <Button
                  key='stop'
                  type='button'
                  variant='outline'
                  onClick={props.onStop}
                >
                  <Square aria-hidden='true' />
                  {t('Stop')}
                </Button>
              ) : (
                <Button
                  key='start'
                  type='submit'
                  disabled={!target}
                  className='relative overflow-hidden'
                >
                  {!reduced && target && (
                    <motion.span
                      aria-hidden='true'
                      className='absolute inset-y-0 left-0 w-1/2 bg-linear-to-r from-transparent via-white/25 to-transparent'
                      initial={{ x: '-120%' }}
                      animate={{ x: '320%' }}
                      transition={{
                        duration: 1.4,
                        repeat: Infinity,
                        repeatDelay: 1.8,
                        ease: 'easeInOut',
                      }}
                    />
                  )}
                  <Play aria-hidden='true' />
                  {t('Start test')}
                </Button>
              )}
              {!isVisitor && (
                <Button
                  type='button'
                  variant='outline'
                  onClick={() => setDecoderOpen(true)}
                >
                  <ScanSearch aria-hidden='true' />
                  {t('Decode signatures offline')}
                </Button>
              )}
              <CollapsibleTrigger render={<Button variant='ghost' />}>
                <Settings2 aria-hidden='true' />
                {settingsOpen ? t('Hide test settings') : t('Test settings')}
              </CollapsibleTrigger>
              <p className='text-muted-foreground basis-full text-xs'>
                {isVisitor
                  ? t(
                      'The server of this site sends the test requests, which use the balance of your key. Your key is not saved.'
                    )
                  : t(
                      'Requests go straight to the upstream and use its quota. Keys are not saved.'
                    )}
              </p>
            </div>
          </Collapsible>
        </form>
      </CardContent>
      {!isVisitor && (
        <DecodeDialog open={decoderOpen} onOpenChange={setDecoderOpen} />
      )}
    </Card>
  )
}
