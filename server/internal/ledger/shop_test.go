package ledger

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// TestFR_AC_4_ShopPosting: P-SHOP is one leg user.available → platform_income of the price, key shop:{order}:pay,
// valid, and all of it is consumption (docs/state-machines.md §7, CI-A-008 (3)); the wallet line names it.
func TestFR_AC_4_ShopPosting(t *testing.T) {
	order, user := ids.NewULID(), ids.NewULID()
	p := ShopPosting(order, user, 50)
	require.NoError(t, p.Validate())
	require.Equal(t, "shop:"+order+":pay", p.Key)
	require.Equal(t, BizShop, p.BizType)
	require.Equal(t, RefShop, p.RefType)
	require.Equal(t, order, p.RefID)
	require.Equal(t, []Leg{{From: UserAvailable(user), To: PlatformIncome(), Amount: 50}}, p.Legs)
	require.EqualValues(t, 50, Consumption(p))
	require.Equal(t, "积分商城兑换", Describe(p.Key))
}

// TestFR_AC_4_ShopIdemPerUser: two users who send the same Idempotency-Key get different shop_orders.idem_key values.
func TestFR_AC_4_ShopIdemPerUser(t *testing.T) {
	require.NotEqual(t, ShopIdem("01JA0000000000000000000000", "k-1"), ShopIdem("01JB0000000000000000000000", "k-1"))
	require.Equal(t, "01JA0000000000000000000000.k-1", ShopIdem("01JA0000000000000000000000", "k-1"))
}
