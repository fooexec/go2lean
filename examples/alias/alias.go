// Package alias is a ground-truth example for countersign's heap model: writes
// through slices and pointers, with the bugs visible only in the mutated
// arguments.
package alias

// Account is a balance with a limit.
type Account struct {
	Balance int
	Limit   int
}

// Deposit adds amt to the balance when it would not exceed the limit. The
// check is made against the old balance, so a deposit can push the balance
// past the limit. It also dereferences a nil account.
func Deposit(a *Account, amt int) bool {
	if amt < 0 {
		return false
	}
	if a.Balance > a.Limit {
		return false
	}
	a.Balance += amt
	return true
}

// SpecDepositWithinLimit: a successful deposit leaves Balance within Limit.
//
// countersign:spec Deposit
func SpecDepositWithinLimit(a *Account, amt int, ret bool) bool {
	if !ret {
		return true
	}
	return a.Balance <= a.Limit
}

// Fill sets every element of xs to v. The loop bound misses the last element.
func Fill(xs []int, v int) {
	for i := 0; i < len(xs)-1; i++ {
		xs[i] = v
	}
}

// SpecFillLast: after Fill, the last element holds v.
//
// countersign:spec Fill
func SpecFillLast(xs []int, v int) bool {
	if len(xs) == 0 {
		return true
	}
	return xs[len(xs)-1] == v
}

// Swap exchanges the two pointees; it is correct, including when p == q.
func Swap(p, q *int) {
	t := *p
	*p = *q
	*q = t
}

// Withdraw removes amt from the balance when enough is available. It
// forgets to reject negative amounts, so a negative withdrawal deposits.
func (a *Account) Withdraw(amt int) bool {
	if a.Balance < amt {
		return false
	}
	a.Balance -= amt
	return true
}

// SpecAccountWithdrawNeverGrows: a withdrawal never increases the balance.
//
// countersign:spec Account.Withdraw
func SpecAccountWithdrawNeverGrows(a *Account, amt int, ret bool) bool {
	if a == nil || !ret {
		return true
	}
	return amt >= 0
}

// Available reports the headroom below the limit; correct.
func (a Account) Available() int {
	return a.Limit - a.Balance
}
