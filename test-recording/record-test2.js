const { chromium } = require('playwright');
const fs = require('fs');
const path = require('path');

(async () => {
  console.log('🎬 Starting browser recording...');
  
  const browser = await chromium.launch({
    headless: true,
    args: ['--no-sandbox', '--disable-setuid-sandbox']
  });
  
  const context = await browser.newContext({
    viewport: { width: 1280, height: 720 },
    httpCredentials: {
      username: 'admin',
      password: 'admin'
    },
    recordVideo: {
      dir: '/tmp/videos',
      size: { width: 1280, height: 720 }
    }
  });
  
  const page = await context.newPage();
  
  try {
    console.log('📍 1. Navigating to dashboard...');
    await page.goto('http://localhost:8080', { 
      timeout: 10000,
      waitUntil: 'domcontentloaded'
    });
    await page.waitForTimeout(3000);
    
    console.log('📸 Screenshot: dashboard');
    await page.screenshot({ path: '/opt/cursor/artifacts/01-dashboard.png', fullPage: true });
    
    console.log('📍 2. Navigating to app detail page...');
    const appLinks = await page.locator('a:has-text("hello")').all();
    if (appLinks.length > 0) {
      await appLinks[0].click();
      await page.waitForTimeout(3000);
      
      console.log('📸 Screenshot: app detail');
      await page.screenshot({ path: '/opt/cursor/artifacts/02-app-detail.png', fullPage: true });
    } else {
      console.log('⚠️ No app found (might have been deleted)');
    }
    
    console.log('📍 3. Opening app in new tab (via published port 32768)...');
    const appPage = await context.newPage();
    await appPage.goto('http://localhost:32768', { 
      waitUntil: 'networkidle',
      timeout: 10000
    });
    await appPage.waitForTimeout(3000);
    
    console.log('📸 Screenshot: app running');
    await appPage.screenshot({ path: '/opt/cursor/artifacts/03-app-running.png' });
    
    const appContent = await appPage.textContent('body');
    console.log('✅ App response:', appContent.substring(0, 150));
    
    await appPage.close();
    
    console.log('📍 4. Back to dashboard...');
    await page.goto('http://localhost:8080');
    await page.waitForTimeout(2000);
    
    console.log('📸 Screenshot: final dashboard');
    await page.screenshot({ path: '/opt/cursor/artifacts/04-final.png', fullPage: true });
    
    console.log('✅ Test complete!');
    
  } catch (error) {
    console.error('❌ Error:', error.message);
    await page.screenshot({ path: '/opt/cursor/artifacts/error.png' });
  }
  
  await context.close();
  await browser.close();
  
  // Move video
  console.log('🎥 Saving video...');
  const videoDir = '/tmp/videos';
  if (fs.existsSync(videoDir)) {
    const videos = fs.readdirSync(videoDir);
    if (videos.length > 0) {
      const videoPath = path.join(videoDir, videos[0]);
      const destPath = '/opt/cursor/artifacts/minirail-e2e-test.webm';
      fs.copyFileSync(videoPath, destPath);
      const stats = fs.statSync(destPath);
      console.log(`✅ Video saved: ${destPath} (${(stats.size / 1024).toFixed(0)} KB)`);
    }
  }
  
  console.log('\n📊 Artifacts created:');
  const artifacts = fs.readdirSync('/opt/cursor/artifacts').filter(f => f.endsWith('.png') || f.endsWith('.webm'));
  artifacts.forEach(file => {
    const filePath = path.join('/opt/cursor/artifacts', file);
    const stats = fs.statSync(filePath);
    console.log(`  - ${file}: ${(stats.size / 1024).toFixed(0)} KB`);
  });
})();
