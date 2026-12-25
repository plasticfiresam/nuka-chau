import { tax } from './tax';
import { rebate } from './rebate';

export function invoice(units: number): number {
  if (units < 0) return preview(-units);
  return units * 100 + tax(units) - rebate(units);
}

export function preview(units: number): number {
  return units > 10 ? invoice(10) : invoice(units);
}
