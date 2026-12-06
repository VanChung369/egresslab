import { describe, expect, it } from 'vitest';
import { computeTooltipPosition } from './overflow-tooltip';

describe('computeTooltipPosition', () => {
  const viewport = { width: 1200, height: 800 };
  const tip = { width: 200, height: 32 };

  it('places the tooltip centered above the target when space allows', () => {
    const pos = computeTooltipPosition(
      { left: 400, top: 300, right: 520, bottom: 320, width: 120 },
      tip,
      viewport
    );
    expect(pos.placement).toBe('top');
    expect(pos.left).toBe(360);
    expect(pos.top).toBe(260);
  });

  it('flips below the target when too close to the top edge', () => {
    const pos = computeTooltipPosition(
      { left: 400, top: 20, right: 500, bottom: 40, width: 100 },
      tip,
      viewport
    );
    expect(pos.placement).toBe('bottom');
    expect(pos.top).toBe(48);
  });

  it('clamps horizontally inside left and right viewport margins', () => {
    const nearLeft = computeTooltipPosition(
      { left: 2, top: 200, right: 32, bottom: 220, width: 30 },
      tip,
      viewport
    );
    expect(nearLeft.left).toBe(12);

    const nearRight = computeTooltipPosition(
      { left: 1150, top: 200, right: 1195, bottom: 220, width: 45 },
      tip,
      viewport
    );
    expect(nearRight.left).toBe(988);
  });
});
