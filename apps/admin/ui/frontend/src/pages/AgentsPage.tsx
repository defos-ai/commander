import { useEffect, useRef, useState } from 'react';
import { ArrowLeft, ArrowUpRight, Bot, KeyRound, LoaderCircle, RefreshCw, Search } from 'lucide-react';
import { getAgent, listAgents, maxStopSelectorIDs } from '../api/agents';
import type { Agent } from '../api/types';
import { AgentDetails, AgentStatus } from '../components/AgentDetails';
import { AgentStopControls } from '../components/AgentStopControls';
import { Button } from '../components/Button';
import type { Connection, Session } from '../connections/types';
import { useCatalogQuery } from '../hooks/useCatalogQuery';
import { useTranslation } from '../i18n';
import '../styles/catalog.css';

export function AgentsPage({ connection, credentials, onSignIn, selectedID: routeID, onSelect, onManageSecrets, onOpenSessions }: {
  connection: Connection;
  credentials?: Session;
  onSignIn: () => void;
  selectedID?: string;
  onSelect?: (id?: string) => void;
  onManageSecrets?: () => void;
  onOpenSessions?: (ownerAgentID?: string) => void;
}) {
  const { t } = useTranslation();
  const [localID, setLocalID] = useState<string>();
  const selectedID = onSelect ? routeID : localID;
  const [search, setSearch] = useState('');
  const heading = useRef<HTMLHeadingElement>(null);
  const focusHeading = useRef(false);
  const query = useCatalogQuery<Agent>({ url: connection.url, credentials, id: selectedID, list: listAgents, get: getAgent, pollInterval: 30_000 });
  const items = query.items ?? [];
  const filter = search.trim().toLocaleLowerCase();
  const visible = items.filter(item => `${item.id} ${item.type} ${item.version || t($ => $.agents.unknownVersion)} ${item.server.hostname} ${item.tags?.join(' ') ?? ''}`.toLocaleLowerCase().includes(filter));
  const error = !credentials ? 'authentication' : query.error?.kind;
  const [checked, setChecked] = useState<string[]>([]);
  const stoppable = (item: Agent) => item.status !== 'stop_requested' && item.status !== 'stopped';
  // Keep only agents still listed and stoppable, in inventory order.
  const checkedIDs = items.filter(item => stoppable(item) && checked.includes(item.id)).map(item => item.id);
  const shownIDs = visible.filter(stoppable).map(item => item.id).slice(0, maxStopSelectorIDs);
  const allShownChecked = shownIDs.length > 0 && shownIDs.every(id => checkedIDs.includes(id));

  function toggle(id: string, on: boolean) {
    setChecked(previous => on ? [...previous.filter(item => item !== id), id].slice(-maxStopSelectorIDs) : previous.filter(item => item !== id));
  }

  useEffect(() => {
    if (focusHeading.current) { heading.current?.focus(); focusHeading.current = false; }
  }, [selectedID]);

  function select(id?: string) { focusHeading.current = true; if (onSelect) onSelect(id); else setLocalID(id); }

  return <section className="catalog-page">
    {selectedID !== undefined && <button className="catalog-back" type="button" onClick={() => select()}>
      <ArrowLeft size={16} aria-hidden="true" />{t($ => $.agents.back)}
    </button>}
    <div className="page-heading">
      <div><h1 ref={heading} tabIndex={-1}>{selectedID ?? t($ => $.agents.title)}</h1>
        {selectedID === undefined && <p>{t($ => $.agents.description)}</p>}
      </div>
      <div className="page-heading-actions">
        {onOpenSessions && <Button variant="secondary" onClick={() => onOpenSessions(selectedID)}>
          {t($ => $.shell.nav.sessions)}
        </Button>}
        {onManageSecrets && <Button variant="secondary" onClick={onManageSecrets}>
          <KeyRound size={15} aria-hidden="true" />{t($ => $.agents.manageSecrets)}
        </Button>}
        {credentials && <Button variant="secondary" onClick={query.refresh} disabled={query.loading || query.refreshing}>
          <RefreshCw size={15} aria-hidden="true" />{query.refreshing ? t($ => $.agents.refreshing) : t($ => $.agents.refresh)}
        </Button>}
      </div>
    </div>
    {credentials && <AgentStopControls connection={connection} credentials={credentials} selectedID={selectedID} agent={query.item}
      available={!error && !query.loading} onRefresh={query.refresh}
      checkedIDs={selectedID === undefined ? checkedIDs : []} onSubmitted={() => setChecked([])} />}
    {error ? <div className="notice" role="alert">
      <p>{t($ => $.agents.errors[error])}</p>
      {error === 'authentication' ? <Button onClick={onSignIn}>{t($ => $.agents.signIn)}</Button>
        : error !== 'not_found' && <Button variant="secondary" onClick={query.refresh}>{t($ => $.agents.retry)}</Button>}
    </div> : query.loading ? <p className="catalog-loading" role="status">
      <LoaderCircle className="connection-form-spinner" size={17} aria-hidden="true" />
      {selectedID === undefined ? t($ => $.agents.loading) : t($ => $.agents.loadingDetail)}
    </p> : query.item ? <AgentDetails agent={query.item} /> : <>
      {items.length > 0 && <div className="catalog-toolbar">
        <label className="catalog-search"><Search size={17} aria-hidden="true" />
          <input type="search" aria-label={t($ => $.agents.search)} placeholder={t($ => $.agents.searchPlaceholder)} value={search} onChange={event => setSearch(event.target.value)} />
        </label>
        <p role="status">{filter ? t($ => $.agents.filtered, { count: visible.length, total: items.length }) : t($ => $.agents.count, { count: items.length })}</p>
      </div>}
      {credentials && shownIDs.length > 0 && <div className="catalog-selection">
        <label><input type="checkbox" checked={allShownChecked}
          onChange={event => setChecked(event.target.checked ? [...new Set([...checkedIDs, ...shownIDs])].slice(0, maxStopSelectorIDs) : checkedIDs.filter(id => !shownIDs.includes(id)))} />
          {t($ => $.agents.selectShown)}</label>
        {checkedIDs.length > 0 && <>
          <span role="status">{t($ => $.agents.selected, { count: checkedIDs.length })}</span>
          <Button variant="secondary" onClick={() => setChecked([])}>{t($ => $.agents.clearSelection)}</Button>
        </>}
        {checkedIDs.length >= maxStopSelectorIDs && <span>{t($ => $.agents.selectionLimit, { max: maxStopSelectorIDs })}</span>}
      </div>}
      {visible.length > 0 ? <ul className="catalog-list">{visible.map(item => <li key={item.id} className={credentials ? 'catalog-selectable' : undefined}>
        {credentials && <input type="checkbox" className="catalog-select" aria-label={t($ => $.agents.select, { id: item.id })}
          checked={checkedIDs.includes(item.id)} disabled={!stoppable(item) || !checkedIDs.includes(item.id) && checkedIDs.length >= maxStopSelectorIDs}
          onChange={event => toggle(item.id, event.target.checked)} />}
        <button type="button" className="catalog-row" aria-label={t($ => $.agents.open, { id: item.id })} onClick={() => select(item.id)}>
          <span className="catalog-row-main"><span className="catalog-row-name">{item.id}</span>
            <span className="catalog-row-description">{item.type}{item.server.hostname && <> · {item.server.hostname}</>}</span>
            <span className="catalog-row-meta"><AgentStatus status={item.status} />
              {item.stale && <span className="catalog-status" data-tone="warning">{t($ => $.agents.stale)}</span>}
              {item.tags?.length ? <span>{t($ => $.agents.tags)}: {item.tags.join(', ')}</span> : null}
              <span className="catalog-row-version">{t($ => $.agents.version)}: {item.version || t($ => $.agents.unknownVersion)}</span>
              <span>{t($ => $.agents.actionReadiness, { ready: item.actions?.filter(action => action.status === 'ready').length ?? 0, total: item.actions?.length ?? 0 })}</span>
            </span>
            <span className="catalog-row-description">{item.work
              ? item.stale ? t($ => $.agents.lastWorkAction, { name: item.work.action_name }) : t($ => $.agents.workAction, { name: item.work.action_name })
              : t($ => $.agents.noWork)}</span>
          </span><ArrowUpRight size={18} aria-hidden="true" />
        </button>
      </li>)}</ul> : <div className="catalog-empty">
        <Bot size={26} strokeWidth={1.3} aria-hidden="true" /><h2>{items.length ? t($ => $.agents.noMatches) : t($ => $.agents.emptyTitle)}</h2>
        {items.length ? <Button variant="secondary" onClick={() => setSearch('')}>{t($ => $.agents.clearSearch)}</Button> : <p>{t($ => $.agents.emptyDescription)}</p>}
      </div>}
    </>}
    {credentials && !query.loading && !error && <p className="catalog-updated">{t($ => $.agents.polling)} {query.checkedAt !== undefined && t($ => $.agents.checked, { time: new Date(query.checkedAt).toLocaleTimeString() })}</p>}
  </section>;
}
