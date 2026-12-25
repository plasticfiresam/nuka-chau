import { price } from './price';

export function rebate(units: number) {
  return units >= 10 ? price(units) * 0.05 : 0;
}
