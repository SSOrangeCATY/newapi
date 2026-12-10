package common

import "testing"

func TestFinancialAuthorityRejectsUnsafeBootModes(t *testing.T) {
	previousDatabase, previousBatch := MainDatabaseType(), BatchUpdateEnabled
	t.Cleanup(func() { SetMainDatabaseType(previousDatabase); BatchUpdateEnabled = previousBatch })
	for _, test := range []struct {
		name, mode, batchFlag string
		dialect               DatabaseType
		batch                 bool
		wantErr               bool
	}{
		{"native mode unchanged", "", "true", DatabaseTypeSQLite, true, false},
		{"postgres synchronous", "postgres", "false", DatabaseTypePostgreSQL, false, false},
		{"in-memory cannot claim postgres authority", "postgres", "false", DatabaseTypeSQLite, false, true},
		{"batch flag cannot override authority", "postgres", "true", DatabaseTypePostgreSQL, false, true},
		{"existing batch mode cannot override authority", "postgres", "false", DatabaseTypePostgreSQL, true, true},
		{"unknown mode cannot silently use cached authority", "Postgres", "false", DatabaseTypePostgreSQL, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("PTCRYS_FINANCIAL_AUTHORITY", test.mode)
			t.Setenv("BATCH_UPDATE_ENABLED", test.batchFlag)
			SetMainDatabaseType(test.dialect)
			BatchUpdateEnabled = test.batch
			if err := ValidateFinancialAuthority(); (err != nil) != test.wantErr {
				t.Fatalf("ValidateFinancialAuthority: got %v, expected error %v", err, test.wantErr)
			}
		})
	}
}
