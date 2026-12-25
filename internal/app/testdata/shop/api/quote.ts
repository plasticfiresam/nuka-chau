export function quote(unitPrice: number, quantity: number) {
  return { total: unitPrice * quantity };
}

export function currency() {
  return 'RUB';
}
