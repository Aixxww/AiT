package trader

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/engine"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/mcp"
	_ "github.com/Aixxww/AiT/mcp/payment"
	_ "github.com/Aixxww/AiT/mcp/provider"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
	"github.com/Aixxww/AiT/trader/aster"
	"github.com/Aixxww/AiT/trader/binance"
	"github.com/Aixxww/AiT/trader/bitget"
	"github.com/Aixxww/AiT/trader/bybit"
	"github.com/Aixxww/AiT/trader/gate"
	"github.com/Aixxww/AiT/trader/hyperliquid"
	"github.com/Aixxww/AiT/trader/indodax"
	"github.com/Aixxww/AiT/trader/kucoin"
	"github.com/Aixxww/AiT/trader/lighter"
	"github.com/Aixxww/AiT/trader/okx"
	"github.com/Aixxww/AiT/wallet"
	"github.com/ethereum/go-ethereum/crypto"
)

func (at *AutoTrader) logTag() string {
	if at == nil {
		return "[trader_id=unknown]"
	}
	if at.name != "" {
		return fmt.Sprintf("[trader_id=%s trader_name=%s]", at.id, at.name)
	}
	return fmt.Sprintf("[trader_id=%s]", at.id)
}

func (at *AutoTrader) logInfof(format string, args ...interface{}) {
	values := append([]interface{}{at.logTag()}, args...)
	logger.Infof("%s "+format, values...)
}

func (at *AutoTrader) logWarnf(format string, args ...interface{}) {
	values := append([]interface{}{at.logTag()}, args...)
	logger.Warnf("%s "+format, values...)
}

func (at *AutoTrader) logErrorf(format string, args ...interface{}) {
	values := append([]interface{}{at.logTag()}, args...)
	logger.Errorf("%s "+format, values...)
}

// AutoTraderConfig auto trading configuration (simplified version - AI makes all decisions)
type AutoTraderConfig struct {
	// Trader identification
	ID      string // Trader unique identifier (for log directory, etc.)
	Name    string // Trader display name
	AIModel string // AI model: "qwen" or "deepseek"

	// Trading platform selection
	Exchange   string // Exchange type: "binance", "bybit", "okx", "bitget", "gate", "hyperliquid", "aster" or "lighter"
	ExchangeID string // Exchange account UUID (for multi-account support)

	// Binance API configuration
	BinanceAPIKey    string
	BinanceSecretKey string

	// Bybit API configuration
	BybitAPIKey    string
	BybitSecretKey string

	// OKX API configuration
	OKXAPIKey     string
	OKXSecretKey  string
	OKXPassphrase string

	// Bitget API configuration
	BitgetAPIKey     string
	BitgetSecretKey  string
	BitgetPassphrase string

	// Gate API configuration
	GateAPIKey    string
	GateSecretKey string

	// KuCoin API configuration
	KuCoinAPIKey     string
	KuCoinSecretKey  string
	KuCoinPassphrase string

	// Indodax API configuration
	IndodaxAPIKey    string
	IndodaxSecretKey string

	// Hyperliquid configuration
	HyperliquidPrivateKey  string
	HyperliquidWalletAddr  string
	HyperliquidTestnet     bool
	HyperliquidUnifiedAcct bool // Unified Account mode: Spot USDC as Perp collateral

	// Aster configuration
	AsterUser       string // Aster main wallet address
	AsterSigner     string // Aster API wallet address
	AsterPrivateKey string // Aster API wallet private key

	// LIGHTER configuration
	LighterWalletAddr       string // LIGHTER wallet address (L1 wallet)
	LighterPrivateKey       string // LIGHTER L1 private key (for account identification)
	LighterAPIKeyPrivateKey string // LIGHTER API Key private key (40 bytes, for transaction signing)
	LighterAPIKeyIndex      int    // LIGHTER API Key index (0-255)
	LighterTestnet          bool   // Whether to use testnet

	// Proxy configuration (per-exchange)
	ProxyURL string // Proxy URL (HTTP/HTTPS/SOCKS5)

	// OD-19: optional exchange referral/broker id; empty = none sent.
	ReferralID string

	// AI configuration
	UseQwen     bool
	DeepSeekKey string
	QwenKey     string

	// Custom AI API configuration
	CustomAPIURL     string
	CustomAPIKey     string
	CustomModelName  string
	Claw402WalletKey string

	// Scan configuration
	ScanInterval time.Duration // Scan interval (recommended 3 minutes)

	// Account configuration
	InitialBalance float64 // Initial balance (for P&L calculation, must be set manually)

	// Risk control (only as hints, AI can make autonomous decisions)
	MaxDailyLoss    float64       // Maximum daily loss percentage (hint)
	MaxDrawdown     float64       // Maximum drawdown percentage (hint)
	StopTradingTime time.Duration // Pause duration after risk control triggers

	// Position mode
	IsCrossMargin bool // true=cross margin mode, false=isolated margin mode

	// Competition visibility
	ShowInCompetition bool // Whether to show in competition page

	// Strategy configuration (use complete strategy config)
	StrategyConfig *store.StrategyConfig // Strategy configuration (includes coin sources, indicators, risk control, prompts, etc.)
}

// AutoTrader automatic trader
type AutoTrader struct {
	id                     string // Trader unique identifier
	name                   string // Trader display name
	aiModel                string // AI model name
	exchange               string // Trading platform type (binance/bybit/etc)
	exchangeID             string // Exchange account UUID
	showInCompetition      bool   // Whether to show in competition page
	config                 AutoTraderConfig
	scopeGateOnce          sync.Once         // U47: lazy runtime-scope gate
	scopeGateInst          *runtimeScopeGate // U47
	trader                 Trader            // Use Trader interface (supports multiple platforms)
	mcpClient              mcp.AIClient
	store                  *store.Store           // Data storage (decision records, etc.)
	strategyEngine         *kernel.StrategyEngine // Strategy engine (uses strategy configuration)
	cycleNumber            int                    // Current cycle number
	initialBalance         float64
	dailyPnL               float64
	customPrompt           string // Custom trading strategy prompt
	overrideBasePrompt     bool   // Whether to override base prompt
	lastResetTime          time.Time
	stopUntil              time.Time
	isRunning              bool
	isRunningMutex         sync.RWMutex        // Mutex to protect isRunning flag
	startTime              time.Time           // System start time
	callCount              int                 // AI call count
	readBackSleep          func(time.Duration) // F04 read-back delay hook (nil = time.Sleep; tests override)
	positionFirstSeenTime  map[string]int64    // Position first seen time (symbol_side -> timestamp in milliseconds)
	positionLocks          sync.Map            // #92 / AUD-D6 per-position lock (positionLockKey -> *positionLock)
	resolvedCfg            resolvedConfigCache // #95: this cycle's store.ResolveHunterV7
	lifecycleRows          lifecycleRowCache   // #93: posKey -> lifecycle row id (protection state)
	stopMonitorCh          chan struct{}       // Used to stop monitoring goroutine
	monitorWg              sync.WaitGroup      // Used to wait for monitoring goroutine to finish
	peakPnLCache           map[string]float64  // Peak profit cache (symbol -> peak P&L percentage)
	peakPnLCacheMutex      sync.RWMutex        // Cache read-write lock
	protectionState        map[string]*positionProtectionState
	protectionStateMutex   sync.Mutex
	lastBalanceSyncTime    time.Time                // Last balance sync time
	userID                 string                   // User ID
	gridState              *GridState               // Grid trading state (only used when StrategyType == "grid_trading")
	claw402WalletAddr      string                   // Claw402 wallet address (derived from private key at start)
	consecutiveAIFailures  int                      // Consecutive AI call failures
	safeMode               bool                     // Safe mode: no new positions, protect existing ones
	safeModeReason         string                   // Why safe mode was activated
	snapshotEngine         *kernel.SnapshotEngine   // Unified IndicatorHub engine (nil = legacy mode)
	contextCacheMutex      sync.RWMutex             // Protects last successful account/position context snapshots
	lastContextBalance     map[string]interface{}   // Last successful account balance response
	lastContextBalanceAt   time.Time                // Last successful account balance time
	lastContextPositions   []map[string]interface{} // Last successful positions response
	lastContextPositionsAt time.Time
	v7OutcomeTracker       *SignalOutcomeTracker
	v7OutcomeCancel        context.CancelFunc
	shadowWalker           *hunterV7ShadowWalker    // U52 live-shadow walker
	conditional            hunterV7ConditionalState // U9 pending trigger entries
	dailyLoss              dailyLossBreaker         // F08 daily-loss breaker state
	openGate               *cycleOpenGate           // AUD-C3 opens of the response being executed (main loop only)
	naked                  nakedPositionAlerts      // AUD-C5 unresolved positions without an exchange stop
}

// NewAutoTrader creates an automatic trader
// st parameter is used to store decision records to database
func NewAutoTrader(config AutoTraderConfig, st *store.Store, userID string) (*AutoTrader, error) {
	// Set default values
	if config.ID == "" {
		config.ID = "default_trader"
	}
	if config.Name == "" {
		config.Name = "Default Trader"
	}
	if config.AIModel == "" {
		if config.UseQwen {
			config.AIModel = "qwen"
		} else {
			config.AIModel = "deepseek"
		}
	}

	// Initialize AI client based on provider
	var mcpClient mcp.AIClient
	aiModel := config.AIModel
	if config.UseQwen && aiModel == "" {
		aiModel = "qwen"
	}

	// Resolve API key (provider-specific overrides)
	apiKey := config.CustomAPIKey
	customURL := config.CustomAPIURL
	switch aiModel {
	case "qwen":
		if config.QwenKey != "" {
			apiKey = config.QwenKey
		}
	case "deepseek", "":
		if config.DeepSeekKey != "" {
			apiKey = config.DeepSeekKey
		}
	}

	if aiModel == "" {
		aiModel = "deepseek"
	}
	mcpClient = newTraderAIClient(aiModel, apiKey, customURL, config.CustomModelName)
	logger.Infof("🤖 [%s] Using %s AI", config.Name, aiModel)

	if config.CustomAPIURL != "" || config.CustomModelName != "" {
		logger.Infof("🔧 [%s] Custom config - URL: %s, Model: %s", config.Name, config.CustomAPIURL, config.CustomModelName)
	}

	// Set default trading platform
	if config.Exchange == "" {
		config.Exchange = "binance"
	}

	// Create corresponding trader based on configuration
	var trader Trader
	var err error

	// Record position mode (general)
	marginModeStr := "Cross Margin"
	if !config.IsCrossMargin {
		marginModeStr = "Isolated Margin"
	}
	logger.Infof("📊 [%s] Position mode: %s", config.Name, marginModeStr)

	switch config.Exchange {
	case "binance":
		logger.Infof("🏦 [%s] Using Binance Futures trading", config.Name)
		bt := binance.NewFuturesTrader(config.BinanceAPIKey, config.BinanceSecretKey, userID, config.ProxyURL)
		bt.SetReferralID(config.ReferralID)
		trader = bt
	case "bybit":
		logger.Infof("🏦 [%s] Using Bybit Futures trading", config.Name)
		bt := bybit.NewBybitTrader(config.BybitAPIKey, config.BybitSecretKey)
		bt.SetReferralID(config.ReferralID)
		trader = bt
	case "okx":
		logger.Infof("🏦 [%s] Using OKX Futures trading", config.Name)
		ot := okx.NewOKXTrader(config.OKXAPIKey, config.OKXSecretKey, config.OKXPassphrase)
		ot.SetReferralID(config.ReferralID)
		trader = ot
	case "bitget":
		logger.Infof("🏦 [%s] Using Bitget Futures trading", config.Name)
		bt := bitget.NewBitgetTrader(config.BitgetAPIKey, config.BitgetSecretKey, config.BitgetPassphrase)
		bt.SetReferralID(config.ReferralID)
		trader = bt
	case "gate":
		logger.Infof("🏦 [%s] Using Gate.io Futures trading", config.Name)
		gt := gate.NewGateTrader(config.GateAPIKey, config.GateSecretKey)
		gt.SetReferralID(config.ReferralID)
		trader = gt
	case "kucoin":
		logger.Infof("🏦 [%s] Using KuCoin Futures trading", config.Name)
		kt := kucoin.NewKuCoinTrader(config.KuCoinAPIKey, config.KuCoinSecretKey, config.KuCoinPassphrase)
		kt.SetPartner(config.ReferralID, os.Getenv(kucoin.PartnerKeyEnv)) // #127: opt-in
		trader = kt
	case "hyperliquid":
		logger.Infof("🏦 [%s] Using Hyperliquid trading", config.Name)
		trader, err = hyperliquid.NewHyperliquidTrader(config.HyperliquidPrivateKey, config.HyperliquidWalletAddr, config.HyperliquidTestnet, config.HyperliquidUnifiedAcct)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize Hyperliquid trader: %w", err)
		}
	case "aster":
		logger.Infof("🏦 [%s] Using Aster trading", config.Name)
		trader, err = aster.NewAsterTrader(config.AsterUser, config.AsterSigner, config.AsterPrivateKey)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize Aster trader: %w", err)
		}
	case "lighter":
		logger.Infof("🏦 [%s] Using LIGHTER trading", config.Name)

		if config.LighterWalletAddr == "" || config.LighterAPIKeyPrivateKey == "" {
			return nil, fmt.Errorf("Lighter requires wallet address and API Key private key")
		}

		// Lighter only supports mainnet (testnet disabled)
		trader, err = lighter.NewLighterTraderV2(
			config.LighterWalletAddr,
			config.LighterAPIKeyPrivateKey,
			config.LighterAPIKeyIndex,
			false, // Always use mainnet for Lighter
		)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize LIGHTER trader: %w", err)
		}
		logger.Infof("✓ LIGHTER trader initialized successfully")
	case "indodax":
		logger.Infof("🏦 [%s] Using Indodax Spot trading", config.Name)
		trader = indodax.NewIndodaxTrader(config.IndodaxAPIKey, config.IndodaxSecretKey)
	default:
		return nil, fmt.Errorf("unsupported trading platform: %s", config.Exchange)
	}

	// Validate initial balance configuration, auto-fetch from exchange if 0
	if config.InitialBalance <= 0 {
		logger.Infof("📊 [%s] Initial balance not set, attempting to fetch current balance from exchange...", config.Name)
		account, err := trader.GetBalance()
		if err != nil {
			return nil, fmt.Errorf("initial balance not set and unable to fetch balance from exchange: %w", err)
		}
		// Try multiple balance field names (different exchanges return different formats)
		balanceKeys := []string{"total_equity", "totalWalletBalance", "wallet_balance", "totalEq", "balance"}
		var foundBalance float64
		for _, key := range balanceKeys {
			if balance, ok := account[key].(float64); ok && balance > 0 {
				foundBalance = balance
				break
			}
		}
		if foundBalance > 0 {
			config.InitialBalance = foundBalance
			logger.Infof("✓ [%s] Auto-fetched initial balance: %.2f USDT", config.Name, foundBalance)
			// Save to database so it persists across restarts
			if st != nil {
				if err := st.Trader().UpdateInitialBalance(userID, config.ID, foundBalance); err != nil {
					logger.Infof("⚠️  [%s] Failed to save initial balance to database: %v", config.Name, err)
				} else {
					logger.Infof("✓ [%s] Initial balance saved to database", config.Name)
				}
			}
		} else {
			return nil, fmt.Errorf("initial balance must be greater than 0, please set InitialBalance in config or ensure exchange account has balance")
		}
	}

	// Get last cycle number (for recovery)
	var cycleNumber int
	if st != nil {
		cycleNumber, _ = st.Decision().GetLastCycleNumber(config.ID)
		logger.Infof("📊 [%s] Decision records will be stored to database", config.Name)
	}

	// Create strategy engine (must have strategy config)
	if config.StrategyConfig == nil {
		return nil, fmt.Errorf("[%s] strategy not configured", config.Name)
	}
	strategyEngine := kernel.NewStrategyEngine(config.StrategyConfig)
	logger.Infof("✓ [%s] Using strategy engine (strategy configuration loaded)", config.Name)

	// Initialize SnapshotEngine — always for non-static sources (unified data path)
	// Hunter/AI500 read from the same Snapshot as IndicatorHub → zero duplicate API calls
	var snapEngine *kernel.SnapshotEngine
	coinSrc := config.StrategyConfig.CoinSource
	needSnapshot := coinSrc.UseIndicatorHub ||
		coinSrc.SourceType == "hunter" || coinSrc.SourceType == "hunter_sniff" ||
		coinSrc.SourceType == "hunter_v7" || coinSrc.SourceType == "ai500"
	if needSnapshot {
		ihCfg := coinSrc.IndicatorHub // may be nil for Hunter/AI500-only mode
		hubCfg := hubConfigFromIndicatorHub(ihCfg)

		var dataCfg datafetch.CollectorConfig
		if ihCfg != nil {
			dataCfg = datafetch.CollectorConfig{
				LunarCrushKey: ihCfg.LunarCrushAPIKey,
			}
		}
		if coinSrc.Hunter != nil {
			dataCfg.IncludeNonCryptoFutures = coinSrc.Hunter.IncludeNonCryptoFutures
			dataCfg.IncludeT2Inputs = coinSrc.Hunter.V7T2Enabled
		}

		se, err := kernel.NewSnapshotEngine(hubCfg, dataCfg)
		if err != nil {
			logger.Warnf("⚠ [%s] Failed to create SnapshotEngine: %v, using legacy mode", config.Name, err)
		} else {
			snapEngine = se
			strategyEngine.SetSnapshotEngine(se)
			logger.Infof("✅ [%s] IndicatorHub unified engine initialized", config.Name)
		}
	}

	// Set up Hunter v7 signal recorder for funnel attribution
	var v7OutcomeTracker *SignalOutcomeTracker
	var shadowWalker *hunterV7ShadowWalker
	if st != nil && coinSrc.SourceType == "hunter_v7" {
		var outcomeTags *store.V7OutcomeTagConfig
		if coinSrc.Hunter != nil {
			outcomeTags = coinSrc.Hunter.V7OutcomeTags
		}
		v7Tags := store.EffectiveV7OutcomeTags(outcomeTags)
		trackerCfg := DefaultTrackerConfig()
		trackerCfg.FeeNetCostPct = v7Tags.FeeNetCostPct
		trackerCfg.WatchAuditMaxTracked = v7Tags.WatchAuditMaxTracked
		var v7ER *hunterV7ERRefresher
		if coinSrc.Hunter != nil && coinSrc.Hunter.V7ExpectedR != nil && coinSrc.Hunter.V7ExpectedR.Enabled {
			v7ER = newHunterV7ERRefresher(store.EffectiveV7ExpectedR(coinSrc.Hunter.V7ExpectedR), v7Tags.FeeNetCostPct,
				func(since time.Time) ([]store.V7CalibrationOutcome, error) {
					return st.HunterV7Signal().CalibrationOutcomes(since, v7Tags.FeeNetCostPct)
				},
				strategyEngine.SetV7ExpectedRCalibration)
			v7ER.maybeRefit(time.Now().UTC())
		}
		v7OutcomeTracker = NewSignalOutcomeTracker(trackerCfg, func(symbol string) float64 {
			price, err := trader.GetMarketPrice(symbol)
			if err != nil || price <= 0 {
				return 0
			}
			return price
		})
		v7OutcomeTracker.SetCandleSource(func(symbol string) *TrackedCandle {
			return latestHunterV7TrackedCandle(snapEngine, symbol)
		})
		v7OutcomeTracker.SetCandleHistorySource(func(symbol string, since time.Time) []TrackedCandle {
			return hunterV7TrackedCandlesSince(snapEngine, symbol, since)
		})
		v7BackfillFetcher := datafetch.NewDataFetcher(datafetch.FetcherConfig{
			Timeout: 8 * time.Second,
			KlineIntervals: []datafetch.KlineInterval{
				{Interval: "1m", Limit: 100},
			},
		})
		v7OutcomeTracker.SetCandleBackfillSource(func(symbol string, from, to time.Time) []TrackedCandle {
			return hunterV7BackfillCandles(v7BackfillFetcher, symbol, from, to)
		})
		// U44: the strict scoreboard walk reads the same native bars
		// through its own source slot (throttled independently of the
		// legacy gap-fill contract).
		v7OutcomeTracker.SetStrictBackfillSource(func(symbol string, from, to time.Time) []TrackedCandle {
			return hunterV7BackfillCandles(v7BackfillFetcher, symbol, from, to)
		})
		// U52: the shadow walker reads the same native bars.
		shadowWalker = &hunterV7ShadowWalker{
			store: st,
			bars: func(symbol string, from, to time.Time) []TrackedCandle {
				return hunterV7BackfillCandles(v7BackfillFetcher, symbol, from, to)
			},
			feePct: func() float64 { return v7Tags.FeeNetCostPct },
		}
		v7OutcomeTracker.SetOutcomeCallback(func(outcome TrackedOutcome) {
			if err := st.HunterV7Signal().UpdateTrackOutcome(outcome.RecordID, store.HunterV7SignalTrackUpdate{
				Status:       string(outcome.Status),
				CurrentPrice: outcome.CurrentPrice,
				ExitPrice:    outcome.ExitPrice,
				StopPrice:    outcome.StopUsed,
				PnLPct:       outcome.PnLPct,
				TP0Done:      outcome.TP0Done,
				TP1Done:      outcome.TP1Done,
				TP2Done:      outcome.TP2Done,
				Remaining:    outcome.RemainingRatio,
				RealizedPnL:  outcome.RealizedPnLPct,
				MFE:          outcome.MaxFavorable,
				MAE:          outcome.MaxAdverse,
				ExitTime:     outcome.ExitTime,
				Snapshots:    outcome.SnapshotJSON,

				FeeNetOutcome:   outcome.FeeNetOutcome,
				FeeNetR:         outcome.FeeNetR,
				FeeNetEntry:     outcome.FeeNetEntry,
				DriftAtEntryPct: outcome.DriftAtEntryPct,

				StrictFeeNetOutcome: outcome.StrictFeeNetOutcome,
				StrictFeeNetR:       outcome.StrictFeeNetR,
				TaintedForLearning:  outcome.TaintedForLearning,
			}); err != nil {
				logger.Warnf("⚠️ [%s] Failed to update V7 tracking outcome: %v", config.Name, err)
			}
		})

		strategyEngine.SetV7SignalRecorder(func(cycleNum int, records []local.V7SignalRecord, regime local.V7MarketRegime) {
			if len(records) == 0 {
				return
			}
			now := time.Now().UTC()
			defer v7ER.maybeRefit(now) // U7 shadow E[R]: applies from the next cycle
			dbRecords := kernel.BuildHunterV7SignalDBRecordsWithAudit(cycleNum, records, now, string(TrackedActive), v7Tags.WatchAudit)
			if err := st.HunterV7Signal().CreateBatch(dbRecords); err != nil {
				logger.Warnf("⚠️ [%s] Failed to persist V7 signal records: %v", config.Name, err)
				return
			}
			for i, dbRec := range dbRecords {
				if dbRec.ID <= 0 || i >= len(records) {
					continue
				}
				rec := records[i]
				if !kernel.HunterV7ShouldTrackRecord(rec, v7Tags.WatchAudit) {
					continue
				}
				entry := kernel.HunterV7SignalEntryPrice(rec.Signal)
				if entry <= 0 || rec.Signal.Invalidation.Price <= 0 {
					continue
				}
				if _, replacedID := v7OutcomeTracker.RegisterWithMeta(
					TrackedSignalMeta{OutcomeSource: rec.Tags.OutcomeSource, TriggerPrice: rec.Tags.TriggerPrice},
					dbRec.ID,
					rec.Signal.Symbol,
					string(rec.Signal.Direction),
					string(rec.Signal.SetupType),
					rec.Tier,
					entry,
					rec.Signal.Invalidation.Price,
					rec.Signal.TP0Price,
					rec.Signal.TP1Price,
					rec.Signal.TP2Price,
					now,
				); replacedID > 0 {
					dupAt := time.Now().UTC()
					if err := st.HunterV7Signal().UpdateTrackOutcome(replacedID, store.HunterV7SignalTrackUpdate{
						Status:   "DUPLICATE_CONTEXT",
						ExitTime: &dupAt,
					}); err != nil {
						logger.Warnf("⚠️ [%s] Failed to mark duplicate V7 tracking context: %v", config.Name, err)
					}
				}
			}
		})

		strategyEngine.SetV7RRVerdictRecorder(func(rec store.HunterV7RRVerdictRecord) {
			if err := st.HunterV7Signal().CreateRRVerdict(&rec); err != nil {
				logger.Warnf("⚠️ [%s] Failed to persist V7 RR verdict (%s %s): %v", config.Name, rec.Symbol, rec.Reason, err)
			}
		})

		strategyEngine.SetV7RegimeVetoRecorder(func(rec store.HunterV7RegimeVetoRecord) {
			if err := st.HunterV7Signal().CreateRegimeVetoVerdict(&rec); err != nil {
				logger.Warnf("⚠️ [%s] Failed to persist V7 regime veto verdict (%s %s): %v", config.Name, rec.Symbol, rec.Reason, err)
			}
		})

		strategyEngine.SetV7CellStatsProvider(newV7CellStatsProvider(st))
		strategyEngine.SetV7GeometryShadowProvider(newV7GeometryShadowProvider(st, func() bool {
			return config.StrategyConfig == nil || !config.StrategyConfig.RiskControl.GeometryEVShadowDisabled
		}))
		strategyEngine.SetV7FamilyImpairmentProvider(newV7BreakerV2Provider(st, func() string {
			if config.StrategyConfig == nil {
				return store.DefaultBreakerV2Mode
			}
			return config.StrategyConfig.RiskControl.EffectiveBreakerV2Mode()
		}, newV7FamilyImpairmentProvider(st, func() bool {
			var hunterCfg *store.V7FamilyDemotionConfig
			if config.StrategyConfig != nil && config.StrategyConfig.CoinSource.Hunter != nil {
				hunterCfg = config.StrategyConfig.CoinSource.Hunter.V7FamilyDemotion
			}
			return *store.EffectiveV7FamilyDemotion(hunterCfg).Enabled
		})))
	}

	return &AutoTrader{
		id:                    config.ID,
		name:                  config.Name,
		aiModel:               config.AIModel,
		exchange:              config.Exchange,
		exchangeID:            config.ExchangeID,
		showInCompetition:     config.ShowInCompetition,
		config:                config,
		trader:                trader,
		mcpClient:             mcpClient,
		store:                 st,
		strategyEngine:        strategyEngine,
		cycleNumber:           cycleNumber,
		initialBalance:        config.InitialBalance,
		lastResetTime:         time.Now(),
		startTime:             time.Now(),
		callCount:             0,
		isRunning:             false,
		positionFirstSeenTime: make(map[string]int64),
		stopMonitorCh:         make(chan struct{}),
		monitorWg:             sync.WaitGroup{},
		peakPnLCache:          make(map[string]float64),
		peakPnLCacheMutex:     sync.RWMutex{},
		protectionState:       make(map[string]*positionProtectionState),
		lastBalanceSyncTime:   time.Now(),
		userID:                userID,
		snapshotEngine:        snapEngine,
		v7OutcomeTracker:      v7OutcomeTracker,
		shadowWalker:          shadowWalker,
	}, nil
}

// Run runs the automatic trading main loop
func (at *AutoTrader) Run() (err error) {
	defer func() {
		at.isRunningMutex.RLock()
		running := at.isRunning
		at.isRunningMutex.RUnlock()
		if r := recover(); r != nil {
			err = fmt.Errorf("auto trader runtime panic: %v", r)
			at.logWarnf("⚠️ Auto trader runtime panic after %d cycles (running=%v): %v", at.callCount, running, r)
			return
		}
		at.logInfof("ℹ️ Auto trader runtime exited after %d cycles (running=%v)", at.callCount, running)
	}()

	at.isRunningMutex.Lock()
	at.isRunning = true
	at.isRunningMutex.Unlock()

	at.stopMonitorCh = make(chan struct{})
	at.startTime = time.Now()

	// U47 startup checkpoint: announce the runtime scope before
	// any monitor or cycle starts.
	at.logRuntimeScopeAtStartup()

	logger.Info("🚀 AI-driven automatic trading system started")
	at.logInfof("💰 Initial balance: %.2f USDT", at.initialBalance)
	at.logInfof("⚙️  Scan interval: %v", at.config.ScanInterval)
	logger.Info("🤖 AI will make full decisions on leverage, position size, stop loss/take profit, etc.")

	// Pre-launch checks for claw402 users
	at.runPreLaunchChecks()
	at.monitorWg.Add(1)
	defer at.monitorWg.Done()

	// #92: reconcile lifecycle rows left in "intent" against the exchange,
	// and re-arm or visibly cancel persisted conditional entries, before the
	// protector and the conditional monitor start.
	at.reconcileLifecycleOnStartup(time.Now())

	// Start drawdown monitoring
	at.startDrawdownMonitor()
	at.startHunterV7ConditionalEntryMonitor()

	if at.v7OutcomeTracker != nil {
		trackerCtx, trackerCancel := context.WithCancel(context.Background())
		at.v7OutcomeCancel = trackerCancel
		at.v7OutcomeTracker.Start(trackerCtx)
		if at.shadowWalker != nil {
			at.shadowWalker.Start(trackerCtx)
		}
		at.monitorWg.Add(1)
		go func() {
			defer at.monitorWg.Done()
			<-at.stopMonitorCh
			trackerCancel()
		}()
		at.logInfof("📈 Hunter v7 signal outcome tracker enabled")
	}

	// Start Lighter order sync if using Lighter exchange
	if at.exchange == "lighter" {
		if lighterTrader, ok := at.trader.(*lighter.LighterTraderV2); ok && at.store != nil {
			lighterTrader.StartOrderSync(at.id, at.exchangeID, at.exchange, at.store, 30*time.Second)
			at.logInfof("🔄 Lighter order+position sync enabled (every 30s)")
		}
	}

	// Start Hyperliquid order sync if using Hyperliquid exchange
	if at.exchange == "hyperliquid" {
		if hyperliquidTrader, ok := at.trader.(*hyperliquid.HyperliquidTrader); ok && at.store != nil {
			hyperliquidTrader.StartOrderSync(at.id, at.exchangeID, at.exchange, at.store, 30*time.Second)
			at.logInfof("🔄 Hyperliquid order+position sync enabled (every 30s)")
		}
	}

	// Start Bybit order sync if using Bybit exchange
	if at.exchange == "bybit" {
		if bybitTrader, ok := at.trader.(*bybit.BybitTrader); ok && at.store != nil {
			bybitTrader.StartOrderSync(at.id, at.exchangeID, at.exchange, at.store, 30*time.Second)
			at.logInfof("🔄 Bybit order+position sync enabled (every 30s)")
		}
	}

	// Start OKX order sync if using OKX exchange
	if at.exchange == "okx" {
		if okxTrader, ok := at.trader.(*okx.OKXTrader); ok && at.store != nil {
			okxTrader.StartOrderSync(at.id, at.exchangeID, at.exchange, at.store, 30*time.Second)
			at.logInfof("🔄 OKX order+position sync enabled (every 30s)")
		}
	}

	// Start Bitget order sync if using Bitget exchange
	if at.exchange == "bitget" {
		if bitgetTrader, ok := at.trader.(*bitget.BitgetTrader); ok && at.store != nil {
			bitgetTrader.StartOrderSync(at.id, at.exchangeID, at.exchange, at.store, 30*time.Second)
			at.logInfof("🔄 Bitget order+position sync enabled (every 30s)")
		}
	}

	// Start Aster order sync if using Aster exchange
	if at.exchange == "aster" {
		if asterTrader, ok := at.trader.(*aster.AsterTrader); ok && at.store != nil {
			asterTrader.StartOrderSync(at.id, at.exchangeID, at.exchange, at.store, 30*time.Second)
			at.logInfof("🔄 Aster order+position sync enabled (every 30s)")
		}
	}

	// Start Binance order sync if using Binance exchange
	if at.exchange == "binance" {
		if binanceTrader, ok := at.trader.(*binance.FuturesTrader); ok && at.store != nil {
			binanceTrader.StartOrderSync(at.id, at.exchangeID, at.exchange, at.store, 60*time.Second)
			at.logInfof("🔄 Binance order+position sync enabled (every 60s)")
		}
	}

	// Start Gate order sync if using Gate exchange
	if at.exchange == "gate" {
		if gateTrader, ok := at.trader.(*gate.GateTrader); ok && at.store != nil {
			gateTrader.StartOrderSync(at.id, at.exchangeID, at.exchange, at.store, 30*time.Second)
			at.logInfof("🔄 Gate order+position sync enabled (every 30s)")
		}
	}

	// Start KuCoin order sync if using KuCoin exchange
	if at.exchange == "kucoin" {
		if kucoinTrader, ok := at.trader.(*kucoin.KuCoinTrader); ok && at.store != nil {
			kucoinTrader.StartOrderSync(at.id, at.exchangeID, at.exchange, at.store, 30*time.Second)
			at.logInfof("🔄 KuCoin order+position sync enabled (every 30s)")
		}
	}

	// Start SnapshotEngine (IndicatorHub) if enabled
	if at.snapshotEngine != nil {
		seCtx, seCancel := context.WithCancel(context.Background())
		at.snapshotEngine.Start(seCtx)
		at.monitorWg.Add(1)
		go func() {
			defer at.monitorWg.Done()
			defer seCancel()
			<-at.stopMonitorCh
		}()
	}

	ticker := time.NewTicker(at.config.ScanInterval)
	defer ticker.Stop()

	// Check if this is a grid trading strategy
	isGridStrategy := at.IsGridStrategy()
	if isGridStrategy {
		at.logInfof("🔲 Grid trading strategy detected, initializing grid...")
		if err := at.InitializeGrid(); err != nil {
			at.logErrorf("❌ Failed to initialize grid: %v", err)
			return fmt.Errorf("grid initialization failed: %w", err)
		}
	}

	// Execute immediately on first run
	if isGridStrategy {
		if err := at.RunGridCycle(); err != nil {
			at.logErrorf("❌ Grid execution failed: %v", err)
		}
	} else {
		if err := at.runCycle(); err != nil {
			at.logErrorf("❌ Execution failed: %v", err)
		}
		at.logInfof("✅ Initial trading cycle completed")
	}

	at.logInfof("🔁 Entering automatic trading scan loop")
	for {
		at.isRunningMutex.RLock()
		running := at.isRunning
		at.isRunningMutex.RUnlock()

		if !running {
			at.logInfof("⏹ isRunning=false, exiting automatic trading main loop")
			break
		}

		// U10: wall clock by default; aligned to the bar close when opted in.
		scanC, releaseScan := at.scanChannel(ticker, isGridStrategy, time.Now())
		select {
		case tickAt := <-scanC:
			releaseScan()
			at.logInfof("⏱ Scan ticker fired at %s", tickAt.Format("2006-01-02 15:04:05"))
			if isGridStrategy {
				if err := at.RunGridCycle(); err != nil {
					at.logErrorf("❌ Grid execution failed: %v", err)
				}
			} else {
				if err := at.runCycle(); err != nil {
					at.logErrorf("❌ Execution failed: %v", err)
				}
				at.logInfof("✅ Scheduled trading cycle completed")
			}
		case <-at.stopMonitorCh:
			releaseScan()
			at.logInfof("⏹ Stop signal received, exiting automatic trading main loop")
			return nil
		}
	}

	return nil
}

// Stop stops the automatic trading
func (at *AutoTrader) Stop() {
	at.isRunningMutex.Lock()
	if !at.isRunning {
		at.isRunningMutex.Unlock()
		return
	}
	at.isRunning = false
	at.isRunningMutex.Unlock()

	if at.v7OutcomeCancel != nil {
		at.v7OutcomeCancel()
	}
	if at.stopMonitorCh != nil {
		close(at.stopMonitorCh) // Notify monitoring goroutine to stop
	}
	at.monitorWg.Wait() // Wait for monitoring goroutine to finish
	at.clearPendingDetailPins()
	logger.Info("⏹ Automatic trading system stopped")
}

func latestHunterV7TrackedCandle(snapshotEngine *kernel.SnapshotEngine, symbol string) *TrackedCandle {
	candles := hunterV7TrackedCandlesSince(snapshotEngine, symbol, time.Time{})
	if len(candles) == 0 {
		return nil
	}
	last := candles[len(candles)-1]
	return &last
}

func hunterV7TrackedCandlesSince(snapshotEngine *kernel.SnapshotEngine, symbol string, since time.Time) []TrackedCandle {
	if snapshotEngine == nil || symbol == "" {
		return nil
	}
	snap := snapshotEngine.GetSnapshot()
	if snap == nil || snap.Symbols == nil {
		return nil
	}
	ss := snap.Symbols[symbol]
	if ss == nil || len(ss.Klines) == 0 {
		return nil
	}
	klines := ss.Klines["1m"]
	if len(klines) == 0 {
		return nil
	}
	out := make([]TrackedCandle, 0, len(klines))
	for _, k := range klines {
		candleTime := time.UnixMilli(k.CloseTime).UTC()
		if !since.IsZero() && !candleTime.After(since) {
			continue
		}
		closePrice := k.Close
		if closePrice <= 0 {
			closePrice = ss.Price
		}
		if closePrice <= 0 {
			continue
		}
		out = append(out, TrackedCandle{
			T:      candleTime,
			Open:   k.Open,
			High:   k.High,
			Low:    k.Low,
			Close:  closePrice,
			Volume: k.Volume,
			Source: TrackedCandleSourceSnapshot,
		})
	}
	return out
}

func hunterV7BackfillCandles(fetcher *datafetch.DataFetcher, symbol string, from, to time.Time) []TrackedCandle {
	if fetcher == nil || symbol == "" || from.IsZero() {
		return nil
	}
	if to.IsZero() || to.Before(from) {
		to = time.Now().UTC()
	}
	minutes := int(to.Sub(from).Minutes()) + 3
	if minutes < 10 {
		minutes = 10
	}
	if minutes > 120 {
		minutes = 120
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	klines, err := fetcher.FetchKlines(ctx, symbol, "1m", minutes)
	if err != nil {
		logger.Warnf("⚠️ Hunter v7 1m backfill failed for %s: %v", symbol, err)
		return nil
	}
	out := make([]TrackedCandle, 0, len(klines))
	for _, k := range klines {
		candleTime := time.UnixMilli(k.CloseTime).UTC()
		if candleTime.Before(from) || candleTime.After(to.Add(time.Minute)) {
			continue
		}
		if k.Close <= 0 {
			continue
		}
		out = append(out, TrackedCandle{
			T:      candleTime,
			Open:   k.Open,
			High:   k.High,
			Low:    k.Low,
			Close:  k.Close,
			Volume: k.Volume,
			Source: TrackedCandleSourceBackfill,
		})
	}
	return out
}

// GetID gets trader ID
func (at *AutoTrader) GetID() string {
	return at.id
}

// GetUnderlyingTrader returns the underlying Trader interface implementation
// This is used by grid trading and other components that need direct exchange access
func (at *AutoTrader) GetUnderlyingTrader() Trader {
	return at.trader
}

// GetName gets trader name
func (at *AutoTrader) GetName() string {
	return at.name
}

// GetAIModel gets AI model
func (at *AutoTrader) GetAIModel() string {
	return at.aiModel
}

// GetExchange gets exchange
func (at *AutoTrader) GetExchange() string {
	return at.exchange
}

// GetShowInCompetition returns whether trader should be shown in competition
func (at *AutoTrader) GetShowInCompetition() bool {
	return at.showInCompetition
}

// SetShowInCompetition sets whether trader should be shown in competition
func (at *AutoTrader) SetShowInCompetition(show bool) {
	at.showInCompetition = show
}

// SetCustomPrompt sets custom trading strategy prompt
func (at *AutoTrader) SetCustomPrompt(prompt string) {
	at.customPrompt = prompt
}

// SetOverrideBasePrompt sets whether to override base prompt
func (at *AutoTrader) SetOverrideBasePrompt(override bool) {
	at.overrideBasePrompt = override
}

// GetSystemPromptTemplate gets current system prompt template name (from strategy config)
func (at *AutoTrader) GetSystemPromptTemplate() string {
	if at.strategyEngine != nil {
		config := at.strategyEngine.GetConfig()
		if config.CustomPrompt != "" {
			return "custom"
		}
	}
	return "strategy"
}

// GetCandidateCoins returns the current candidate coin set from the trader's strategy engine.
func (at *AutoTrader) GetCandidateCoins() ([]kernel.CandidateCoin, error) {
	if at.strategyEngine == nil {
		return nil, fmt.Errorf("strategy engine not configured")
	}
	return at.strategyEngine.GetCandidateCoinsWithSnapshot()
}

// GetSnapshotEngine returns the live SnapshotEngine if this trader was started
// with a snapshot-backed coin source (hunter_v7 / hunter / ai500 / IndicatorHub).
// Safe for read-only reuse by AI test-run; callers must not Start/Stop it.
func (at *AutoTrader) GetSnapshotEngine() *kernel.SnapshotEngine {
	if at == nil {
		return nil
	}
	if at.snapshotEngine != nil {
		return at.snapshotEngine
	}
	if at.strategyEngine != nil {
		return at.strategyEngine.GetSnapshotEngine()
	}
	return nil
}

// IsRunning reports whether the auto-trader loop is active.
func (at *AutoTrader) IsRunning() bool {
	if at == nil {
		return false
	}
	at.isRunningMutex.RLock()
	defer at.isRunningMutex.RUnlock()
	return at.isRunning
}

// GetStrategyConfig returns the current strategy config used by the trader.
func (at *AutoTrader) GetStrategyConfig() *store.StrategyConfig {
	if at.strategyEngine == nil {
		return at.config.StrategyConfig
	}
	return at.strategyEngine.GetConfig()
}

// GetStore gets data store (for external access to decision records, etc.)
func (at *AutoTrader) GetStore() *store.Store {
	return at.store
}

// calculatePnLPercentage calculates P&L percentage (based on margin, automatically considers leverage)
// Return rate = Unrealized P&L / Margin x 100%
func calculatePnLPercentage(unrealizedPnl, marginUsed float64) float64 {
	if marginUsed > 0 {
		return (unrealizedPnl / marginUsed) * 100
	}
	return 0.0
}

// runPreLaunchChecks performs pre-launch checks for claw402 users (wallet balance, runway estimate)
func (at *AutoTrader) runPreLaunchChecks() {
	if !store.IsClaw402Config(at.config.AIModel) {
		return
	}

	logger.Info("🔍 Running pre-launch checks (claw402)...")

	// Derive wallet address from CustomAPIKey (which is the private key for claw402)
	if at.config.CustomAPIKey != "" {
		// Try to derive address using go-ethereum
		addr := deriveWalletAddress(at.config.CustomAPIKey)
		if addr != "" {
			at.claw402WalletAddr = addr
			logger.Infof("💳 [%s] Claw402 wallet: %s", at.name, addr)

			// Query USDC balance
			balance, err := wallet.QueryUSDCBalance(addr)
			if err != nil {
				logger.Warnf("⚠️ [%s] Could not query USDC balance: %v", at.name, err)
			} else {
				// Estimate runway
				scanMinutes := int(at.config.ScanInterval.Minutes())
				modelName := at.config.CustomModelName
				if modelName == "" {
					modelName = "deepseek"
				}
				dailyCost, runway := store.EstimateRunway(balance, modelName, scanMinutes)
				logger.Infof("💰 [%s] USDC Balance: $%.2f | Daily AI cost: ~$%.2f | Runway: ~%.1f days",
					at.name, balance, dailyCost, runway)

				if balance < 1.0 {
					logger.Warnf("⚠️ [%s] Low USDC balance! Consider topping up.", at.name)
				}
				if balance <= 0 {
					logger.Errorf("🚨 [%s] USDC balance is ZERO — AI calls will fail!", at.name)
				}
			}
		}
	}

	logger.Info("✅ Pre-launch checks complete")
}

// deriveWalletAddress derives an Ethereum address from a hex private key
func deriveWalletAddress(privateKeyHex string) string {
	// Remove 0x prefix if present
	if len(privateKeyHex) > 2 && privateKeyHex[:2] == "0x" {
		privateKeyHex = privateKeyHex[2:]
	}

	privateKey, err := crypto.HexToECDSA(privateKeyHex)
	if err != nil {
		return ""
	}

	address := crypto.PubkeyToAddress(privateKey.PublicKey)
	return address.Hex()
}

// newTraderAIClient builds the trader's AI client for a provider. "custom"
// (Settings → AI models → other model, #75) is the generic OpenAI-compatible
// client configured with the entry's base URL and model name; like every
// OpenAI-compatible client it takes the default streaming decision path.
func newTraderAIClient(provider, apiKey, customURL, customModelName string) mcp.AIClient {
	var client mcp.AIClient
	if provider != "custom" {
		client = mcp.NewAIClientByProvider(provider)
	}
	if client == nil {
		client = mcp.New()
	}
	// Payment providers (claw402) ignore customURL
	switch provider {
	case "claw402":
		client.SetAPIKey(apiKey, "", customModelName)
	default:
		client.SetAPIKey(apiKey, customURL, customModelName)
	}
	return client
}

// hubConfigFromIndicatorHub overrides the IndicatorHub defaults with the
// strategy's coin_source.indicator_hub settings (nil = defaults).
func hubConfigFromIndicatorHub(ihCfg *store.IndicatorHubCfg) engine.HubConfig {
	hubCfg := engine.DefaultHubConfig()
	// Override defaults with user config (only when IndicatorHub config exists)
	if ihCfg != nil && ihCfg.TechWeight > 0 {
		hubCfg.TechWeight = ihCfg.TechWeight
	}
	if ihCfg != nil && ihCfg.QuantWeight > 0 {
		hubCfg.QuantWeight = ihCfg.QuantWeight
	}
	if ihCfg != nil && ihCfg.SocialWeight > 0 {
		hubCfg.SocialWeight = ihCfg.SocialWeight
	}
	// #157: nil keeps the default (social on).
	if ihCfg != nil && ihCfg.SocialEnabled != nil {
		hubCfg.SocialEnabled = *ihCfg.SocialEnabled
	}
	if ihCfg != nil && ihCfg.DirectionMargin > 0 {
		hubCfg.DirectionMargin = ihCfg.DirectionMargin
	}
	if ihCfg != nil && ihCfg.GradeSThreshold > 0 {
		hubCfg.GradeSThreshold = ihCfg.GradeSThreshold
	}
	if ihCfg != nil && ihCfg.GradeAThreshold > 0 {
		hubCfg.GradeAThreshold = ihCfg.GradeAThreshold
	}
	if ihCfg != nil && ihCfg.GradeBThreshold > 0 {
		hubCfg.GradeBThreshold = ihCfg.GradeBThreshold
	}
	if ihCfg != nil && ihCfg.StopLossATR > 0 {
		hubCfg.StopLossATR = ihCfg.StopLossATR
	}
	if ihCfg != nil && ihCfg.TP1ATR > 0 {
		hubCfg.TP1ATR = ihCfg.TP1ATR
	}
	if ihCfg != nil && ihCfg.TP2ATR > 0 {
		hubCfg.TP2ATR = ihCfg.TP2ATR
	}
	if ihCfg != nil && ihCfg.TP3ATR > 0 {
		hubCfg.TP3ATR = ihCfg.TP3ATR
	}
	if ihCfg != nil && ihCfg.MaxSignalsPerCycle > 0 {
		hubCfg.MaxSignalsPerCycle = ihCfg.MaxSignalsPerCycle
	}
	if ihCfg != nil && ihCfg.MinScore > 0 {
		hubCfg.MinScore = ihCfg.MinScore
	}
	if ihCfg != nil && ihCfg.CooldownMinutes > 0 {
		hubCfg.CooldownMinutes = ihCfg.CooldownMinutes
	}
	if ihCfg != nil && ihCfg.TopNForScoring > 0 {
		hubCfg.TopNForScoring = ihCfg.TopNForScoring
	}
	return hubCfg
}
