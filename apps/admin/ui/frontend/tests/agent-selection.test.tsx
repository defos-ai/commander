import { act, fireEvent, screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { agentStopAPI } from './fakes/agent-selection';
import { readyAgent, stopRequested, view } from './fixtures/agent-selection';

describe('stopping selected agents', () => {
  it('sends checked agents as one ids selector and reports each outcome', async () => {
    const first = readyAgent('1');
    const second = readyAgent('2');
    const unchecked = readyAgent('3');
    const api = agentStopAPI([first, second, unchecked], {
      status: 202, body: { items: [stopRequested(first)], errors: [{ id: second.id, error: 'agent_not_matched' }] },
    });
    await act(async () => { view(); });

    fireEvent.click(await screen.findByRole('checkbox', { name: `Select ${first.id}` }));
    fireEvent.click(screen.getByRole('checkbox', { name: `Select ${second.id}` }));
    expect(screen.getByText('2 agents selected')).toBeVisible();
    await act(async () => { fireEvent.click(screen.getByRole('button', { name: 'Stop selected (2)' })); });
    const dialog = screen.getByRole('dialog', { name: 'Stop selected agents' });
    expect(within(dialog).getByText(first.id)).toBeVisible();
    expect(within(dialog).queryByText(unchecked.id)).toBeNull();
    fireEvent.click(within(dialog).getByRole('checkbox', { name: 'I confirm stopping the agents selected above.' }));
    await act(async () => { fireEvent.click(within(dialog).getByRole('button', { name: 'Request stop' })); });

    expect(api.submissions()).toEqual([{ selector: { ids: [first.id, second.id] } }]);
    const results = screen.getByRole('region', { name: 'Stop results' });
    const accepted = within(results).getAllByRole('listitem').find(item => item.textContent?.includes(first.id))!;
    const unmatched = within(results).getAllByRole('listitem').find(item => item.textContent?.includes(second.id))!;
    expect(within(accepted).getByText('Stop requested')).toBeVisible();
    expect(unmatched).toHaveTextContent('No current agent matched this ID');
    expect(screen.queryByRole('button', { name: /Stop selected/ })).toBeNull();
  });

  it('shows agent tags and stops a tag group through the filter dialog', async () => {
    const tagged = { ...readyAgent('5'), tags: ['validation'] };
    const api = agentStopAPI([tagged, readyAgent('6')], { status: 202, body: { items: [stopRequested(tagged)] } });
    await act(async () => { view(); });

    expect(await screen.findByText('Tags: validation')).toBeVisible();
    await act(async () => { fireEvent.click(screen.getByRole('button', { name: 'Stop agents' })); });
    const dialog = screen.getByRole('dialog', { name: 'Stop agents' });
    fireEvent.change(within(dialog).getByLabelText('Tag'), { target: { value: 'validation' } });
    fireEvent.click(within(dialog).getByRole('checkbox', { name: 'I confirm stopping the agents selected above.' }));
    await act(async () => { fireEvent.click(within(dialog).getByRole('button', { name: 'Request stop' })); });

    expect(api.submissions()).toEqual([{ selector: { tags: ['validation'] } }]);
    expect(within(screen.getByRole('region', { name: 'Stop results' })).getByText('Stop requested')).toBeVisible();
  });

  it('does not offer agents that are already stopping', async () => {
    const stopping = stopRequested(readyAgent('4'));
    agentStopAPI([stopping], { status: 200, body: { items: [] } });
    await act(async () => { view(); });

    expect(await screen.findByRole('checkbox', { name: `Select ${stopping.id}` })).toBeDisabled();
  });
});
