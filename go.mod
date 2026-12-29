module github.com/nds-stack/gowa-voip-meowcaller

go 1.25.0

// For Linux/CI/VPS builds without go.work, pin github.com/purpshell/meowcaller
// (or replace it with github.com/nds-stack/meowcaller at the target commit).
require github.com/rs/zerolog v1.35.1
