package service

import "github.com/QuantumNous/new-api/model"

// LegacyWindowSubscriptionFunding never applies a wallet delta, even when the
// group reaches its cap or funding lookup fails. Old subscription groups did
// not fall back to a wallet. A standard group uses the ordinary wallet flow.
type LegacyWindowSubscriptionFunding struct {
	userID   int
	group    string
	key      string
	reserved int64
	admitted bool
}

func (s *LegacyWindowSubscriptionFunding) Source() string { return BillingSourceSubscription }
func (s *LegacyWindowSubscriptionFunding) PreConsume(amount int) error {
	_, err := model.ReserveLegacyEntitlement(s.userID, s.group, s.key, int64(amount))
	if err == nil {
		s.reserved = int64(amount)
		s.admitted = true
	}
	return err
}
func (s *LegacyWindowSubscriptionFunding) Settle(delta int) error {
	return model.FinishLegacyEntitlement(s.key, s.userID, s.reserved+int64(delta), false)
}
func (s *LegacyWindowSubscriptionFunding) Refund() error {
	return model.FinishLegacyEntitlement(s.key, s.userID, 0, true)
}
func (s *LegacyWindowSubscriptionFunding) adjust(delta int) error {
	if err := model.LegacyEntitlementAdjust(s.key, s.userID, int64(delta)); err != nil {
		return err
	}
	s.reserved += int64(delta)
	return nil
}
