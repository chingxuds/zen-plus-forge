import { FormGroup, Switch, Tooltip } from '@blueprintjs/core';
import { useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';

import { AppToaster } from '@/common/toaster';
import { useProxyState } from '@/context/ProxyStateContext';
import { GetSetSystemProxy, SetSetSystemProxy } from 'wails/go/config/Config';

// zen-forge: controls whether starting Zen rewrites the OS system proxy.
// When off, the local proxy (including the mixed HTTP/SOCKS5 port) still runs,
// but applications must be pointed at it explicitly.
export function SystemProxySwitch() {
  const { t } = useTranslation();
  const { isProxyRunning } = useProxyState();
  const [state, setState] = useState({ enabled: true, loading: true });

  useEffect(() => {
    (async () => {
      try {
        const enabled = await GetSetSystemProxy();
        setState({ enabled, loading: false });
      } catch (err) {
        setState({ enabled: true, loading: false });
        AppToaster.show({
          message: t('systemProxySwitch.loadError', { error: err }),
          intent: 'danger',
        });
      }
    })();
  }, []);

  async function onChange() {
    const next = !state.enabled;
    setState({ ...state, enabled: next, loading: true });
    try {
      await SetSetSystemProxy(next);
      setState({ enabled: next, loading: false });
    } catch (err) {
      setState({ ...state, enabled: !next, loading: false });
      AppToaster.show({
        message: t('systemProxySwitch.saveError', { error: err }),
        intent: 'danger',
      });
    }
  }

  return (
    <FormGroup
      label={t('systemProxySwitch.label')}
      helperText={t('systemProxySwitch.description')}
    >
      <Tooltip
        content={t('common.stopProxyToModify') as string}
        disabled={!isProxyRunning}
        placement="top"
      >
        <Switch
          id="set-system-proxy"
          checked={state.enabled}
          large
          disabled={state.loading || isProxyRunning}
          onChange={onChange}
        />
      </Tooltip>
    </FormGroup>
  );
}
