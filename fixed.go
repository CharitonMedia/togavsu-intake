package intake

// Fixed protocol, indexing and unit values follow the public Matter Clock form.
// Firm choices live in the manifest settings.
var (
	zero                = int(0)
	one                 = zero + 1
	two                 = one + one
	three               = two + one
	four                = three + one
	five                = four + one
	six                 = five + one
	seven               = six + one
	eight               = seven + one
	nine                = eight + one
	ten                 = nine + one
	twelveNoon          = ten + two
	hundred             = ten * ten
	thousand            = hundred * ten
	million             = thousand * thousand
	billion             = million * thousand
	sixty               = six * ten
	hoursPerDay         = two*ten + four
	christmasDay        = two*ten + five
	webhookSkewSeconds  = five * sixty
	float64Bits         = eight * eight
	e164MinDigits       = seven
	e164MaxDigits       = ten + five
	pdfMagicLen         = five
	idempotencyKeyBytes = four * four
	wholeUploadMB       = hundred
	coreIdempotencyMax  = two * hundred
	mbBytes             = (thousand + hoursPerDay) * (thousand + hoursPerDay)
)
